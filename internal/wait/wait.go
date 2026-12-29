// Package wait polls a commit's workflow runs, or one run, until they finish. It does
// no IO: the Poller and the Clock are injected, so timeouts and resumes are tested
// without a network and without waiting.
package wait

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/current"
	"github.com/akira-toriyama/cifail/internal/model"
)

const (
	DefaultTimeout      = 30 * time.Minute
	DefaultMaxBlock     = 540 * time.Second // < the agent shell's 600s kill: return pending first
	DefaultStartupGrace = 60 * time.Second  // no-runs-yet window before concluding no_runs

	// MaxFailedPolls is how many polls in a row may fail on a core.TransientError
	// before Run stops asking.
	MaxFailedPolls = 5
)

// RunState is wait's own type, so that wait does not import gh.
type RunState struct {
	ID           int64
	WorkflowID   int64 // with Event, what started the run: see current.Of
	CheckSuiteID int64 // the check suite the run reports into
	Name         string
	Status       string // queued | in_progress | completed
	Conclusion   string
	Event        string
	HTMLURL      string
	SHA          string
	StartedAt    time.Time
	// InsteadOf is the id of the cancelled run that this one took the place of, or 0
	// (see follow).
	InsteadOf int64
	// Unlisted marks a run built from a check suite that no listed run belongs
	// to (see withUnlisted). It has no ID and no logs.
	Unlisted bool
}

// JobState is a job of a run, as GitHub lists it.
type JobState struct {
	ID      int64
	Name    string
	Status  string // completed, or e.g. queued or in_progress
	HTMLURL string
}

// Suite is a GitHub Actions check suite. Every workflow run reports into exactly one.
type Suite struct {
	ID         int64
	Status     string
	Conclusion string
	CreatedAt  time.Time
	HTMLURL    string
}

// MissingChecks are the checks that the base branch of a pull request requires and that
// nothing has reported on its commit.
type MissingChecks struct {
	Base  string
	Names []string
	// Unfinished names the checks of the commit that have not finished.
	Unfinished []string
}

type Poller interface {
	// Target returns the commit the verdict reports. Run asks until it gets an
	// answer, then never again.
	Target(ctx context.Context) (string, error)
	// Runs returns the current snapshot of the runs being waited on: every run
	// of a commit, or the one run `wait --run` names. The adapter owns which.
	Runs(ctx context.Context) ([]RunState, error)
	// Newer returns the newest run that the same workflow, event and branch have had since
	// the run runID, which the last Runs returned, and false when there is none. Run asks
	// only with Options.Follow.
	Newer(ctx context.Context, runID int64) (RunState, bool, error)
	// Suites returns the commit's GitHub Actions check suites, or nil when the
	// target is one run. Run asks only when every listed run has completed.
	Suites(ctx context.Context) ([]Suite, error)
	// MissingChecks returns no Names when the target is not a pull request, and when
	// GitHub does not say what is required or what was reported. Run asks only when the
	// runs alone would end the wait with exit 0.
	MissingChecks(ctx context.Context) (MissingChecks, error)
	// Excerpts returns the failed jobs of a red run and the budget they used. A
	// result next to an error lacks only the log lines, and its Note says why: it
	// still makes a verdict. A *core.StartedAgainError says that the run was started
	// again after Runs returned it as completed.
	Excerpts(ctx context.Context, runID int64) (*model.Result, error)
	// Recheck asks once more about a run that Excerpts has read, which is the Run of
	// its result. A *core.StartedAgainError says that the run was started again while
	// it was read. Any other error means that GitHub did not say.
	Recheck(ctx context.Context, read model.Run) error
	// Jobs returns the jobs GitHub lists for each of the runs, by run id. A run that
	// the result lacks was not answered for, and the error says why. Run asks once,
	// about the runs that have not finished, right before it returns a verdict that
	// is not final. The adapter owns how long the answer may take.
	Jobs(ctx context.Context, runIDs []int64) (map[int64][]JobState, error)
}

// Clock's Sleep returns the error of ctx when it is cancelled, so a Ctrl-C does not
// sit out the interval.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

type Options struct {
	Timeout      time.Duration // overall deadline, from the start of the earliest unfinished run
	Interval     time.Duration // pause between polls; zero picks it by pollInterval
	MaxBlock     time.Duration // per-invocation ceiling (shell-safety); returns pending
	StartupGrace time.Duration // how long GitHub gets to list a run that it has started
	Follow       bool          // judge a cancelled run by the newest run of its branch
}

// Run waits out a rate limit, polls again after a transient failure up to
// MaxFailedPolls times in a row, and returns every other Poller error as it is. After
// a Ctrl-C the error may be ctx's own or the Poller's, so the caller has to look at ctx.
func Run(ctx context.Context, p Poller, clk Clock, o Options) (model.Verdict, error) {
	callStart := clk.Now()
	st := state{quietSince: callStart}
	for {
		if err := ctx.Err(); err != nil {
			return model.Verdict{}, err
		}
		v, err := st.poll(ctx, p, clk, callStart, o)
		limit, limited := errors.AsType[*core.RateLimitError](err)
		_, transient := errors.AsType[*core.TransientError](err)
		switch {
		case err == nil:
			st.failedPolls = 0
		case transient:
			st.failedPolls++
		case !limited:
			return model.Verdict{}, err
		}
		if v != nil {
			return *v, nil
		}
		now := clk.Now()
		giveUp, ceiling := st.failedPolls > MaxFailedPolls, now.Sub(callStart) >= o.MaxBlock
		if st.logless != nil && (giveUp || ceiling) {
			return *st.logless, nil
		}
		if giveUp {
			return model.Verdict{}, err
		}
		// The deadline measures how long the still-unfinished runs have been
		// going — not legs that already completed (e.g. an earlier stage of a
		// workflow chain), whose old start would time us out prematurely. A
		// not-yet-started (queued, zero StartedAt) run leaves it to MaxBlock.
		unfinishedSince := earliestIncompleteStart(st.runs)
		if !unfinishedSince.IsZero() && now.Sub(unfinishedSince) >= o.Timeout {
			return st.pending(ctx, p, "timed_out", clk, err)
		}
		if ceiling {
			return st.pending(ctx, p, "pending", clk, err)
		}
		d := o.Interval
		switch {
		case limited:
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

// state is what a wait has learned so far. It outlives a poll that a rate limit or a
// transient failure cut short, so the verdict can still report the last runs seen.
type state struct {
	sha  string
	runs []RunState
	// replaced is how many listed runs current.Of left out of runs.
	replaced int
	// cancelledSince is when, with Options.Follow, a poll first found a cancelled run and
	// no newer one. It is zero while there is no such run.
	cancelledSince time.Time
	// missing is what the last poll found that the pull request lacks, although its runs
	// gave nothing more to wait for.
	missing MissingChecks
	// quietSince is since when no poll has found anything unfinished on the commit, or
	// zero after one that has. It starts as the start of the call, like the wait for a
	// first run: a call with the least --max-block could not say that a check is missing
	// if its time counted from the first answer.
	quietSince time.Time

	seenRuns    bool
	failedPolls int // transient failures since the last poll that succeeded
	// logless is the verdict of a commit that is known to be red, kept while a
	// request is still worth making again: the one for a log, the one that asks about a
	// run once more, or the one for the run that cancelled another. When the polls after
	// it fail too, or the call ends, the wait ends with this verdict and not with their
	// error.
	logless *model.Verdict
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
	listed, err := p.Runs(ctx)
	if err != nil {
		return nil, err
	}
	runs := current.Of(listed, func(r RunState) current.Run {
		return current.Run{ID: r.ID, WorkflowID: r.WorkflowID, Event: r.Event}
	})
	replaced := len(listed) - len(runs)
	if o.Follow {
		if runs, err = follow(ctx, p, runs); err != nil {
			return nil, err
		}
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
		runs = withUnlisted(runs, listed, suites)
	}
	st.runs, st.replaced, st.missing = runs, replaced, MissingChecks{}
	if len(runs) == 0 {
		// Only conclude no_runs before we have ever seen a run for this sha; a
		// transient empty list after runs appeared must not read as green.
		if st.seenRuns || clk.Now().Sub(callStart) < o.StartupGrace {
			return nil, nil
		}
		if wait, err := st.waitForChecks(ctx, p, clk, o); wait || err != nil {
			return nil, err
		}
		if len(st.missing.Names) == 0 {
			return &model.Verdict{SHA: st.sha, Status: "completed", Conclusion: "no_runs",
				Runs: []model.RunOutcome{},
				Note: "no workflow runs found for this sha (nothing triggered on this event, or the push has not registered yet)"}, nil
		}
		return st.terminalVerdict(ctx, p, 0)
	}
	st.seenRuns = true
	if !allCompleted(runs) {
		st.logless = nil // a rerun, or a run that began after the red one
		st.cancelledSince, st.quietSince = time.Time{}, time.Time{}
		return nil, nil
	}
	if overallConclusion(runs) == "success" {
		st.logless = nil // the red run was started again, and is green now
		if wait, err := st.waitForChecks(ctx, p, clk, o); wait || err != nil {
			return nil, err
		}
	}
	// GitHub can show a run as cancelled before it lists the run that cancelled it: the
	// list was 3 seconds late after 1 of 3 pushes (glyph-livefire, 2026-12-27). A commit
	// that is red for another run too stays red whatever the newer run does.
	unfollowed := o.Follow && overallConclusion(runs) == "cancelled"
	switch {
	case !unfollowed:
		st.cancelledSince = time.Time{}
	case st.cancelledSince.IsZero():
		st.cancelledSince = clk.Now()
	}
	v, err := st.terminalVerdict(ctx, p, elapsedS(clk, earliestStart(runs)))
	if err != nil {
		if v != nil {
			st.logless = v
		}
		return nil, err
	}
	if unfollowed && clk.Now().Sub(st.cancelledSince) < o.StartupGrace {
		st.logless = v
		return nil, nil
	}
	return v, nil
}

// waitForChecks reports whether the wait has to go on for a check that the pull request
// requires and that nothing has reported. A workflow that never starts leaves no trace in
// the run list or in the check suites: a commit message that quoted `[skip ci]` left only
// CodeQL to run, and wait reported success (glyph pull request 457, 2026-12-29).
//
// A run can be listed late, and another service can report a check without any run, so a
// check is given Options.StartupGrace to come. After that it is taken for one that never
// comes. While something else on the commit is unfinished the time does not count, because
// GitHub adds a job that waits for others only when those have ended. prq draws the same
// line between NOT_REPORTED and MISSING.
func (st *state) waitForChecks(ctx context.Context, p Poller, clk Clock, o Options) (bool, error) {
	missing, err := p.MissingChecks(ctx)
	if err != nil {
		return false, err
	}
	st.missing = missing
	switch {
	case len(missing.Names) == 0:
		return false, nil
	case len(missing.Unfinished) > 0:
		st.quietSince = time.Time{}
		return true, nil
	case st.quietSince.IsZero():
		st.quietSince = clk.Now()
	}
	return clk.Now().Sub(st.quietSince) < o.StartupGrace, nil
}

// follow puts in the place of each cancelled run the newest run that the same workflow,
// event and branch have had since, so that the verdict waits for it. It asks at each poll,
// so a run that is cancelled in its turn gives way to the next. A newer run is all it
// goes by, and not who cancelled the run: a run that was cancelled by hand, or by the
// re-run of an older commit, has no newer one until the next push, and stays cancelled.
func follow(ctx context.Context, p Poller, runs []RunState) ([]RunState, error) {
	out := slices.Clone(runs)
	for i, r := range runs {
		if r.Conclusion != "cancelled" {
			continue
		}
		newer, ok, err := p.Newer(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			newer.InsteadOf = r.ID
			out[i] = newer
		}
	}
	return out, nil
}

// pending is the verdict of a wait that ends before its runs are known to have
// finished. When the last poll failed, with pollErr, the runs are as old as the last
// poll GitHub answered. Their jobs are then not asked for: an answer would be newer
// than the runs it is printed under, and GitHub has just failed to give one.
//
// The only error is that of ctx.
func (st *state) pending(ctx context.Context, p Poller, conclusion string, clk Clock, pollErr error) (model.Verdict, error) {
	v := model.Verdict{SHA: st.sha, Status: "in_progress", Conclusion: conclusion,
		ElapsedS: elapsedS(clk, earliestStart(st.runs)), Runs: summaries(st.runs),
		UnfinishedS: elapsedS(clk, earliestIncompleteStart(st.runs)), MissingChecks: st.missing.Names}
	notes := st.listNotes()
	limit, limited := errors.AsType[*core.RateLimitError](pollErr)
	switch {
	case pollErr == nil:
		jobNotes, err := st.unfinishedJobs(ctx, p, v.Runs)
		if err != nil {
			return model.Verdict{}, err
		}
		notes = append(notes, jobNotes...)
	case limited:
		notes = append(notes, fmt.Sprintf("GitHub's API rate limit is used up until %s; the runs are as last seen before that",
			limit.ResetAt.UTC().Format(time.RFC3339)))
	default:
		notes = append(notes, fmt.Sprintf("the last poll failed: %v; the runs are as last seen before that", pollErr))
	}
	v.Note = strings.Join(notes, "; ")
	return v, nil
}

// needsNote keeps a reader from taking the unfinished jobs of a run for all that is
// left of it.
const needsNote = "more jobs can be left than the unfinished ones named here: GitHub lists a job that waits for another through `needs` only after that one has finished"

// unfinishedJobs gives each run of outs that has not finished the jobs of it that have
// not finished either, and returns what the note says about them. outs is in the order
// of st.runs. A run known only through its check suite has no id to ask by.
//
// A failed request costs the verdict the jobs and nothing else, so the only error is
// that of ctx: a Ctrl-C ends the request with an error like any other, and a verdict
// would hide the Ctrl-C.
func (st *state) unfinishedJobs(ctx context.Context, p Poller, outs []model.RunOutcome) ([]string, error) {
	var ids []int64
	for _, r := range st.runs {
		if r.Status != "completed" && !r.Unlisted {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	listed, err := p.Jobs(ctx, ids)
	if cerr := ctx.Err(); cerr != nil {
		return nil, cerr
	}
	answered := 0
	for i, r := range st.runs {
		jobs, ok := listed[r.ID] // listed holds runs of ids only
		if !ok {
			continue
		}
		answered++
		outs[i].UnfinishedJobs = []model.UnfinishedJob{}
		for _, j := range jobs {
			if j.Status != "completed" {
				outs[i].UnfinishedJobs = append(outs[i].UnfinishedJobs,
					model.UnfinishedJob{ID: j.ID, Name: j.Name, Status: j.Status, HTMLURL: j.HTMLURL})
			}
		}
	}
	var notes []string
	if answered > 0 {
		notes = append(notes, needsNote)
	}
	if err != nil {
		// One line, like every note: an error can quote a response body.
		notes = append(notes, fmt.Sprintf("the jobs of %d unfinished run(s) are not listed: %s",
			len(ids)-answered, strings.Join(strings.Fields(err.Error()), " ")))
	}
	return notes, nil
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

// withUnlisted appends to runs one Unlisted RunState per suite that no run in
// listed reports into: a run the commit has and the run list does not show. Its
// state is the suite's, and its start is the suite's creation, so the deadline
// counts it like any other unfinished run. listed is every run the list returned,
// because a run that current.Of left out still has its suite.
func withUnlisted(runs, listed []RunState, suites []Suite) []RunState {
	known := make(map[int64]bool, len(listed))
	for _, r := range listed {
		known[r.CheckSuiteID] = true
	}
	for _, s := range suites {
		if known[s.ID] {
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

// listNotes says, once per verdict, what a reader of the commit's run list would
// not expect: runs that are left out, runs of another commit, runs that carry no id or
// name, a cancelled run that follow found no newer run for, and required checks that
// nothing has reported.
func (st *state) listNotes() []string {
	var notes []string
	if st.replaced > 0 {
		notes = append(notes, fmt.Sprintf("%d older run(s) of this commit are left out: a newer run of the same workflow and event replaced each", st.replaced))
	}
	for _, r := range st.runs {
		if r.InsteadOf != 0 {
			notes = append(notes, fmt.Sprintf("%s: run %d was cancelled, and the newest run of its workflow, event and branch counts instead: run %d of commit %s",
				r.Name, r.InsteadOf, r.ID, r.SHA[:min(7, len(r.SHA))]))
		}
	}
	if !st.cancelledSince.IsZero() {
		notes = append(notes, "no newer run was found to follow in the place of a cancelled one")
	}
	unlisted := 0
	for _, r := range st.runs {
		if r.Unlisted {
			unlisted++
		}
	}
	if unlisted > 0 {
		notes = append(notes, fmt.Sprintf("the run list did not return %d run(s) of this commit; each is reported from its check suite, without logs", unlisted))
	}
	if n := len(st.missing.Names); n > 0 {
		notes = append(notes, fmt.Sprintf("%s requires %d check(s) that nothing has reported on this commit: %s",
			st.missing.Base, n, strings.Join(st.missing.Names, ", ")))
		if len(st.missing.Unfinished) > 0 {
			notes = append(notes, "they can still come while another check is unfinished: "+strings.Join(st.missing.Unfinished, ", "))
		}
	}
	return notes
}

// missingNote gives what keeps a check from ever coming. None of it leaves a run to open.
const missingNote = "possible reasons: `[skip ci]` in the commit message, a conflict with the base branch, " +
	"a path or branch filter of the workflow, or a job that has another name now"

func summaries(runs []RunState) []model.RunOutcome {
	outs := make([]model.RunOutcome, len(runs))
	for i, r := range runs {
		outs[i] = model.RunOutcome{ID: r.ID, Name: r.Name, Status: r.Status,
			Conclusion: r.Conclusion, Event: r.Event, HTMLURL: r.HTMLURL, Unlisted: r.Unlisted}
		if r.InsteadOf != 0 {
			outs[i].InsteadOf, outs[i].SHA = r.InsteadOf, r.SHA
		}
	}
	return outs
}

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

// terminalVerdict is the verdict of st.runs once all of them have completed. It returns
// the verdict next to a core.TransientError when the log of a red run could not be
// fetched and may be there at the next poll. A log that is gone for good is no error
// here: the note of its run says so.
//
// It returns no verdict and no error when a red run turns out to have been started
// again: a poll reads the run list first and the jobs and the log of each red run after
// it, and the rerun came after the list. The wait then goes on, as it does when the run
// list itself shows a rerun. Another run that stays red does not end it, because a
// verdict reports runs that have finished. The log of that run is asked for again at the
// poll that ends the wait, since that run can be started again too.
//
// Each run is asked about twice. Excerpts asks before it reads the jobs and the log.
// Recheck asks after the log of the last red run is read, and not after the log of its
// own run, so that it also finds a run started again while the log of another was read. A
// rerun after that is not seen: the verdict says how the run had finished by then.
//
// A Recheck that GitHub does not answer leaves the verdict standing. When the failure
// can pass, a rate limit or a core.TransientError, the verdict comes next to the error,
// to be asked about again at the next poll, like one whose log could not be fetched.
func (st *state) terminalVerdict(ctx context.Context, p Poller, elapsed int) (*model.Verdict, error) {
	outs := summaries(st.runs)
	var retry error
	var budget model.Budget
	notes := st.listNotes()
	read := map[int]model.Run{} // by the index in st.runs
	for i, r := range st.runs {
		// Red with no step logs to download: a conclusion such as
		// startup_failure, or a run with no id to ask for them.
		if r.Conclusion != "failure" || r.Unlisted {
			if runFailed(r.Conclusion) {
				notes = append(notes, r.Name+": "+r.Conclusion+" (see "+r.HTMLURL+")")
			}
			continue
		}
		res, err := p.Excerpts(ctx, r.ID)
		if again, ok := errors.AsType[*core.StartedAgainError](err); ok {
			st.startedAgain(i, again)
			return nil, nil
		}
		if err != nil {
			if res == nil {
				return nil, err
			}
			if _, transient := errors.AsType[*core.TransientError](err); transient {
				retry = err
			}
		}
		if res == nil {
			continue
		}
		read[i] = res.Run
		outs[i].Jobs = res.Jobs
		budget.LimitBytes = res.Budget.LimitBytes
		budget.UsedBytes += res.Budget.UsedBytes
		budget.OmittedLines += res.Budget.OmittedLines
		if res.Note != "" {
			notes = append(notes, r.Name+": "+res.Note)
		}
	}
	v := model.Verdict{SHA: st.sha, Status: "completed", Conclusion: overallConclusion(st.runs),
		ElapsedS: elapsed, Runs: outs, Budget: budget, MissingChecks: st.missing.Names}
	if len(v.MissingChecks) > 0 {
		v.Conclusion = "missing_checks"
		notes = append(notes, missingNote)
	}
	if len(notes) > 0 {
		v.Note = strings.Join(notes, "; ")
	}
	for i := range st.runs {
		run, ok := read[i]
		if !ok {
			continue
		}
		err := p.Recheck(ctx, run)
		if again, ok := errors.AsType[*core.StartedAgainError](err); ok {
			st.startedAgain(i, again)
			return nil, nil
		}
		// A Ctrl-C ends the request with an error like any other, and a verdict would
		// hide the Ctrl-C.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		_, limited := errors.AsType[*core.RateLimitError](err)
		_, transient := errors.AsType[*core.TransientError](err)
		if limited || transient {
			return &v, err
		}
	}
	return &v, retry
}

// startedAgain records that run i, which the run list gave as finished and red, has been
// started again since. Until the next poll the run is as GitHub gave it when asked by its
// id, without a start: the start it had belongs to the attempt that failed, and the
// deadline leaves a run that has not started alone. A verdict kept for an outage answers
// for that attempt too.
func (st *state) startedAgain(i int, again *core.StartedAgainError) {
	st.runs[i].Status, st.runs[i].Conclusion, st.runs[i].StartedAt = again.Status, again.Conclusion, time.Time{}
	st.logless = nil
}

// ExitCode uses 124 for both pending and timed_out. The JSON conclusion tells them
// apart.
func ExitCode(v model.Verdict) core.Code {
	switch v.Conclusion {
	case "success", "no_runs":
		return core.CodeOK // 0
	case "failure", "cancelled", "missing_checks":
		// Red, so that a shell && stops here. A check that never comes is not 124: a
		// caller runs the command again on that code, and would do so for good.
		return core.Code(1)
	case "pending", "timed_out":
		return core.CodeNotConcluded // 124
	default:
		return core.CodeAPI // 3 — unexpected conclusion
	}
}
