// Package wait blocks until a commit's GitHub Actions workflow runs (or one run
// named by id) finish, then assembles a worst-of Verdict — embedding failed-step excerpts (via the existing
// extract pipeline) when red. It owns no IO: a Poller (gh-backed) and a Clock are
// injected, so the poll / timeout / resume / aggregation logic is unit-tested with
// fakes. A ctx threads through the poll loop and the injected Clock so an interrupt
// (Ctrl-C) cancels the minutes-long block promptly. Exit codes: 0 green|no_runs,
// 1 red, 124 pending|timed_out (130 interrupt is mapped by the caller).
package wait

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
)

// Defaults the cli passes; tests pass their own.
const (
	DefaultTimeout      = 30 * time.Minute
	DefaultMaxBlock     = 540 * time.Second // < the agent shell's 600s kill: return pending first
	DefaultStartupGrace = 60 * time.Second  // no-runs-yet window before concluding no_runs
)

// RunState is a workflow run's poll snapshot (wait-local, so wait needs no gh dep).
type RunState struct {
	ID           int64
	CheckSuiteID int64 // the check suite the run reports into
	Name         string
	Status       string // queued | in_progress | completed
	Conclusion   string
	Event        string
	HTMLURL      string
	StartedAt    time.Time
	// Unlisted marks a run built from a check suite that no listed run belongs
	// to (see withUnlisted). It has no ID and no logs.
	Unlisted bool
}

// Suite is one GitHub Actions check suite of the commit. Every workflow run
// reports into exactly one.
type Suite struct {
	ID         int64
	Status     string
	Conclusion string
	CreatedAt  time.Time
	HTMLURL    string
}

// Poller is the IO wait depends on, satisfied by a gh-backed adapter in cli.
type Poller interface {
	// Target returns the commit the verdict reports. Run asks until it gets an
	// answer, then never again.
	Target(ctx context.Context) (string, error)
	// Runs returns the current snapshot of the runs being waited on: every run
	// of a commit, or the one run `wait --run` names. The adapter owns which.
	Runs(ctx context.Context) ([]RunState, error)
	// Suites returns the commit's GitHub Actions check suites, or nil when the
	// target is one run. Run asks only when every listed run has completed.
	Suites(ctx context.Context) ([]Suite, error)
	Excerpts(ctx context.Context, runID int64) (*model.Result, error) // failing-run jobs + budget
}

// Clock is injected so tests neither sleep nor read the wall clock. Sleep takes a
// ctx and returns its error if cancelled mid-sleep, so a Ctrl-C interrupts the
// wait between polls instead of blocking for the full interval.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// Options configures one wait invocation.
type Options struct {
	Timeout      time.Duration // overall deadline, from the earliest run's start
	Interval     time.Duration // pause between polls; zero picks it by pollInterval
	MaxBlock     time.Duration // per-invocation ceiling (shell-safety); returns pending
	StartupGrace time.Duration
}

// Run polls the Poller's runs until terminal, the deadline, or the per-call ceiling,
// and returns the assembled Verdict. A rate limit is waited out; every other
// Poller (API/IO) error propagates unchanged.
// On a Ctrl-C it returns a cancellation error — ctx.Err() from the loop guard or
// the sleep, or the poller's own context-canceled error if the interrupt lands
// mid-poll — which the caller maps to the interrupt exit via ctx.Err().
func Run(ctx context.Context, p Poller, clk Clock, o Options) (model.Verdict, error) {
	callStart := clk.Now()
	var st state
	for {
		if err := ctx.Err(); err != nil {
			return model.Verdict{}, err
		}
		v, err := st.poll(ctx, p, clk, callStart, o)
		var limit *core.RateLimitError
		if err != nil && !errors.As(err, &limit) {
			return model.Verdict{}, err
		}
		if v != nil {
			return *v, nil
		}
		now := clk.Now()
		// The deadline measures how long the still-unfinished runs have been
		// going — not legs that already completed (e.g. an earlier stage of a
		// workflow chain), whose old start would time us out prematurely. A
		// not-yet-started (queued, zero StartedAt) run leaves it to MaxBlock.
		unfinishedSince := earliestIncompleteStart(st.runs)
		if !unfinishedSince.IsZero() && now.Sub(unfinishedSince) >= o.Timeout {
			return st.pending("timed_out", clk, limit), nil
		}
		if now.Sub(callStart) >= o.MaxBlock {
			return st.pending("pending", clk, limit), nil
		}
		d := o.Interval
		switch {
		case limit != nil:
			// A second past the reset, because GitHub states it in whole seconds.
			// The floor keeps a local clock that runs ahead of GitHub's from
			// asking every second until the real reset. The deadline caps the
			// sleep, because no poll before the reset would notice it passing.
			d = max(limit.ResetAt.Sub(now)+time.Second, pollInterval(0))
			if !unfinishedSince.IsZero() {
				d = min(d, o.Timeout-now.Sub(unfinishedSince))
			}
		case d == 0:
			d = pollInterval(waitedFor(st.runs, callStart, now))
		}
		// Never sleep past the per-call ceiling, or a large --interval would let
		// the shell's 600s kill land before we return pending.
		d = min(d, o.MaxBlock-now.Sub(callStart))
		if err := clk.Sleep(ctx, d); err != nil {
			return model.Verdict{}, err
		}
	}
}

// state is what a wait has learned so far. It outlives a poll that a rate limit
// cut short, so the verdict can still report the last runs seen.
type state struct {
	sha      string
	runs     []RunState
	seenRuns bool
}

// poll asks once. It returns the verdict when the wait is over, and nil when the
// runs have not finished.
func (st *state) poll(ctx context.Context, p Poller, clk Clock, callStart time.Time, o Options) (*model.Verdict, error) {
	if st.sha == "" {
		sha, err := p.Target(ctx)
		if err != nil {
			return nil, err
		}
		st.sha = sha
	}
	runs, err := p.Runs(ctx)
	if err != nil {
		return nil, err
	}
	// The run list is a search and can lag: a queued run was missing from it
	// for minutes while every listed run was green (chord pull request 245,
	// 2026-12-07), and wait reported success. So before a list with nothing
	// left to wait for is believed, including the empty one, it is checked
	// against the commit's check suites.
	if allCompleted(runs) {
		suites, err := p.Suites(ctx)
		if err != nil {
			return nil, err
		}
		runs = withUnlisted(runs, suites)
	}
	st.runs = runs
	if len(runs) == 0 {
		// Only conclude no_runs before we have ever seen a run for this sha; a
		// transient empty list after runs appeared must not read as green.
		if !st.seenRuns && clk.Now().Sub(callStart) >= o.StartupGrace {
			return &model.Verdict{SHA: st.sha, Status: "completed", Conclusion: "no_runs",
				Runs: []model.RunOutcome{},
				Note: "no workflow runs found for this sha (nothing triggered on this event, or the push has not registered yet)"}, nil
		}
		return nil, nil
	}
	st.seenRuns = true
	if !allCompleted(runs) {
		return nil, nil
	}
	v, err := terminalVerdict(ctx, p, st.sha, runs, elapsedS(clk, earliestStart(runs)))
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// pending is the verdict of a wait that ends before its runs are known to have
// finished. With a limit, the runs are as old as the last poll GitHub answered.
func (st *state) pending(conclusion string, clk Clock, limit *core.RateLimitError) model.Verdict {
	v := pendingVerdict(st.sha, conclusion, st.runs, elapsedS(clk, earliestStart(st.runs)))
	if limit == nil {
		return v
	}
	note := fmt.Sprintf("GitHub's API rate limit is used up until %s; the runs are as last seen before that",
		limit.ResetAt.UTC().Format(time.RFC3339))
	if v.Note != "" {
		note = v.Note + "; " + note
	}
	v.Note = note
	return v
}

// pollInterval is the pause before the next poll when the caller set none. It
// widens with how long the wait has gone on, so a short CI is noticed within 10
// seconds and a long wait costs about 60 requests an hour. At a fixed 10 seconds each
// waiting session spent 360 an hour, and a few of them waiting on a runner queue
// used up the account's 5000 REST requests an hour (2026-12-15).
func pollInterval(waited time.Duration) time.Duration {
	switch {
	case waited < 2*time.Minute:
		return 10 * time.Second
	case waited < 10*time.Minute:
		return 30 * time.Second
	default:
		return time.Minute
	}
}

// waitedFor is how long the unfinished runs have been going. It is measured from
// their start, not from this call's, so the call that resumes a pending wait
// polls as slowly as the one before it ended. Before any run is listed it falls
// back to the call's own start.
func waitedFor(runs []RunState, callStart, now time.Time) time.Duration {
	if s := earliestIncompleteStart(runs); !s.IsZero() {
		return now.Sub(s)
	}
	return now.Sub(callStart)
}

func elapsedS(clk Clock, start time.Time) int {
	if start.IsZero() {
		return 0
	}
	d := clk.Now().Sub(start)
	if d < 0 {
		d = 0
	}
	return int(d.Seconds())
}

func earliestStart(runs []RunState) time.Time {
	var min time.Time
	for _, r := range runs {
		if r.StartedAt.IsZero() {
			continue
		}
		if min.IsZero() || r.StartedAt.Before(min) {
			min = r.StartedAt
		}
	}
	return min
}

// earliestIncompleteStart is earliestStart restricted to runs that have not yet
// completed — the ones the deadline is actually waiting on.
func earliestIncompleteStart(runs []RunState) time.Time {
	var min time.Time
	for _, r := range runs {
		if r.Status == "completed" || r.StartedAt.IsZero() {
			continue
		}
		if min.IsZero() || r.StartedAt.Before(min) {
			min = r.StartedAt
		}
	}
	return min
}

func allCompleted(runs []RunState) bool {
	for _, r := range runs {
		if r.Status != "completed" {
			return false
		}
	}
	return true
}

// withUnlisted appends one Unlisted RunState per suite that no run in runs
// reports into: a run the commit has and the run list does not show. Its state
// is the suite's, and its start is the suite's creation, so the deadline counts
// it like any other unfinished run.
func withUnlisted(runs []RunState, suites []Suite) []RunState {
	listed := make(map[int64]bool, len(runs))
	for _, r := range runs {
		listed[r.CheckSuiteID] = true
	}
	for _, s := range suites {
		if listed[s.ID] {
			continue
		}
		runs = append(runs, RunState{
			CheckSuiteID: s.ID, Unlisted: true,
			Name:   fmt.Sprintf("unlisted run (check suite %d)", s.ID),
			Status: s.Status, Conclusion: s.Conclusion, HTMLURL: s.HTMLURL, StartedAt: s.CreatedAt,
		})
	}
	return runs
}

// unlistedNote says, once per verdict, why some runs carry no id or name.
func unlistedNote(runs []RunState) string {
	n := 0
	for _, r := range runs {
		if r.Unlisted {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("the run list did not return %d run(s) of this commit; each is reported from its check suite, without logs", n)
}

func summaries(runs []RunState) []model.RunOutcome {
	outs := make([]model.RunOutcome, len(runs))
	for i, r := range runs {
		outs[i] = model.RunOutcome{ID: r.ID, Name: r.Name, Status: r.Status,
			Conclusion: r.Conclusion, Event: r.Event, HTMLURL: r.HTMLURL, Unlisted: r.Unlisted}
	}
	return outs
}

func pendingVerdict(sha, conclusion string, runs []RunState, elapsed int) model.Verdict {
	return model.Verdict{SHA: sha, Status: "in_progress", Conclusion: conclusion,
		ElapsedS: elapsed, Runs: summaries(runs), Note: unlistedNote(runs)}
}

// runFailed reports conclusions that make the overall verdict red.
func runFailed(conclusion string) bool {
	switch conclusion {
	case "failure", "startup_failure", "timed_out", "action_required", "stale":
		return true
	}
	return false
}

func overallConclusion(runs []RunState) string {
	red, cancelled := false, false
	for _, r := range runs {
		if runFailed(r.Conclusion) {
			red = true
		}
		if r.Conclusion == "cancelled" {
			cancelled = true
		}
	}
	switch {
	case red:
		return "failure"
	case cancelled:
		return "cancelled"
	default:
		return "success"
	}
}

func terminalVerdict(ctx context.Context, p Poller, sha string, runs []RunState, elapsed int) (model.Verdict, error) {
	outs := summaries(runs)
	var budget model.Budget
	var notes []string
	if n := unlistedNote(runs); n != "" {
		notes = append(notes, n)
	}
	for i, r := range runs {
		// Red with no step logs to download: a conclusion such as
		// startup_failure, or a run with no id to ask for them.
		if r.Conclusion != "failure" || r.Unlisted {
			if runFailed(r.Conclusion) {
				notes = append(notes, r.Name+": "+r.Conclusion+" (see "+r.HTMLURL+")")
			}
			continue
		}
		res, err := p.Excerpts(ctx, r.ID)
		if err != nil {
			return model.Verdict{}, err
		}
		if res == nil {
			continue
		}
		outs[i].Jobs = res.Jobs
		budget.LimitBytes = res.Budget.LimitBytes
		budget.UsedBytes += res.Budget.UsedBytes
		budget.OmittedLines += res.Budget.OmittedLines
		if res.Note != "" {
			notes = append(notes, r.Name+": "+res.Note)
		}
	}
	v := model.Verdict{SHA: sha, Status: "completed", Conclusion: overallConclusion(runs),
		ElapsedS: elapsed, Runs: outs, Budget: budget}
	if len(notes) > 0 {
		v.Note = strings.Join(notes, "; ")
	}
	return v, nil
}

// ExitCode maps a verdict's conclusion to cifail's process exit code. wait extends
// the extract contract with 124 (not concluded); the JSON conclusion disambiguates
// pending (re-run to resume) from timed_out (give up).
func ExitCode(v model.Verdict) core.Code {
	switch v.Conclusion {
	case "success", "no_runs":
		return core.CodeOK // 0
	case "failure", "cancelled":
		return core.Code(1) // red — CI concluded failure/cancelled; shell && stops here
	case "pending", "timed_out":
		return core.CodeNotConcluded // 124
	default:
		return core.CodeAPI // 3 — unexpected conclusion
	}
}
