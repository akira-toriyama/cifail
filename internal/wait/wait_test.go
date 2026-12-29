package wait

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
)

var epoch = time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)

// onSleep lets a test act between two polls, for example to cancel the context.
type fakeClock struct {
	t       time.Time
	onSleep func()
	slept   []time.Duration
}

func newClock() *fakeClock          { return &fakeClock{t: epoch} }
func (c *fakeClock) Now() time.Time { return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.onSleep != nil {
		c.onSleep()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.t = c.t.Add(d)
	c.slept = append(c.slept, d)
	return nil
}

// fakePoller repeats the last entry of a script once it has run out.
type fakePoller struct {
	polls    [][]RunState
	i        int
	excerpts map[int64]*model.Result
	pollErr  error

	suites     [][]Suite
	si         int
	suiteCalls int
	suiteErr   error
	// With clk set, every request in [limitFrom, limitTo) is refused for a rate
	// limit that resets at limitTo; refused counts them.
	clk                *fakeClock
	limitFrom, limitTo time.Time
	refused            int

	excerptCalls []int64
	// rechecks answers the Recheck calls in order, and nil once it has run out.
	rechecks     []error
	recheckCalls []int64
	// asked is every request about one run, in order: "log 1", "recheck 1".
	asked []string

	// jobs is what Jobs lists for a run, by the id of the run. With jobsErr set, Jobs
	// fails at the run jobsErrAt and answers for the runs asked before it.
	jobs      map[int64][]JobState
	jobsErr   error
	jobsErrAt int64
	jobsAsked [][]int64

	// newer is what Newer finds for a run, by the id of the run and in the order of the
	// calls. A zero RunState is none, and the last entry repeats.
	newer      map[int64][]RunState
	newerErr   error
	newerAsked []int64

	// missing is what MissingChecks finds, in the order of the calls. The last entry
	// repeats. missingErrs answers the first calls instead, one error each.
	missing      []MissingChecks
	missingErrs  []error
	missingCalls int
}

func (p *fakePoller) Target(context.Context) (string, error) {
	if err := p.limited(); err != nil {
		return "", err
	}
	return "sha", nil
}

func (p *fakePoller) limited() error {
	if p.clk == nil || !p.clk.Now().Before(p.limitTo) || p.clk.Now().Before(p.limitFrom) {
		return nil
	}
	p.refused++
	return &core.RateLimitError{Err: core.APIf("rate limit"), ResetAt: p.limitTo}
}

func (p *fakePoller) Suites(context.Context) ([]Suite, error) {
	p.suiteCalls++
	if p.suiteErr != nil {
		return nil, p.suiteErr
	}
	if len(p.suites) == 0 {
		return nil, nil
	}
	s := p.suites[p.si]
	if p.si < len(p.suites)-1 {
		p.si++
	}
	return s, nil
}

func (p *fakePoller) Runs(context.Context) ([]RunState, error) {
	if err := p.limited(); err != nil {
		return nil, err
	}
	if p.pollErr != nil {
		return nil, p.pollErr
	}
	r := p.polls[p.i]
	if p.i < len(p.polls)-1 {
		p.i++
	}
	return r, nil
}
func (p *fakePoller) Excerpts(_ context.Context, id int64) (*model.Result, error) {
	if err := p.limited(); err != nil {
		return nil, err
	}
	p.logAsked(id)
	res := p.excerpts[id]
	if res != nil {
		// A result names its run, as a real one does.
		named := *res
		named.Run.ID = id
		res = &named
	}
	return res, nil
}

func (p *fakePoller) Newer(_ context.Context, id int64) (RunState, bool, error) {
	if err := p.limited(); err != nil {
		return RunState{}, false, err
	}
	n := 0
	for _, asked := range p.newerAsked {
		if asked == id {
			n++
		}
	}
	p.newerAsked = append(p.newerAsked, id)
	if p.newerErr != nil {
		return RunState{}, false, p.newerErr
	}
	script := p.newer[id]
	if len(script) == 0 {
		return RunState{}, false, nil
	}
	r := script[min(n, len(script)-1)]
	return r, r.ID != 0, nil
}

func (p *fakePoller) logAsked(id int64) {
	p.excerptCalls = append(p.excerptCalls, id)
	p.asked = append(p.asked, fmt.Sprintf("log %d", id))
}

func (p *fakePoller) Recheck(_ context.Context, read model.Run) error {
	if err := p.limited(); err != nil {
		return err
	}
	p.recheckCalls = append(p.recheckCalls, read.ID)
	p.asked = append(p.asked, fmt.Sprintf("recheck %d", read.ID))
	if n := len(p.recheckCalls); n <= len(p.rechecks) {
		return p.rechecks[n-1]
	}
	return nil
}

func (p *fakePoller) Jobs(_ context.Context, ids []int64) (map[int64][]JobState, error) {
	if err := p.limited(); err != nil {
		return nil, err
	}
	p.jobsAsked = append(p.jobsAsked, ids)
	out := map[int64][]JobState{}
	for _, id := range ids {
		if p.jobsErr != nil && id == p.jobsErrAt {
			return out, p.jobsErr
		}
		out[id] = p.jobs[id]
	}
	return out, nil
}

func (p *fakePoller) MissingChecks(context.Context) (MissingChecks, error) {
	if err := p.limited(); err != nil {
		return MissingChecks{}, err
	}
	p.missingCalls++
	n := p.missingCalls - 1
	if n < len(p.missingErrs) {
		return MissingChecks{}, p.missingErrs[n]
	}
	if len(p.missing) == 0 {
		return MissingChecks{}, nil
	}
	return p.missing[min(n-len(p.missingErrs), len(p.missing)-1)], nil
}

func againErr(status, conclusion string) *core.StartedAgainError {
	return &core.StartedAgainError{Err: core.APIf("the run was started again"), Status: status, Conclusion: conclusion}
}

func opts() Options {
	return Options{Timeout: 300 * time.Second, Interval: 10 * time.Second,
		MaxBlock: 540 * time.Second, StartupGrace: 60 * time.Second}
}
func completed(id int64, name, concl string) RunState {
	return RunState{ID: id, Name: name, Status: "completed", Conclusion: concl, StartedAt: epoch}
}
func running(id int64, name string) RunState {
	return RunState{ID: id, Name: name, Status: "in_progress", StartedAt: epoch}
}

func TestGreen(t *testing.T) {
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "success"), completed(2, "lint", "success")}}}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" || v.Status != "completed" {
		t.Fatalf("got %+v", v)
	}
	if ExitCode(v) != core.CodeOK {
		t.Errorf("exit = %d, want 0", ExitCode(v))
	}
	if v.Runs[0].Jobs != nil {
		t.Errorf("green run must carry no jobs")
	}
}

func TestRedEmbedsExcerpts(t *testing.T) {
	p := &fakePoller{
		polls: [][]RunState{{completed(1, "ci", "failure"), completed(2, "lint", "success")}},
		excerpts: map[int64]*model.Result{1: {
			Jobs: []model.Job{{ID: 9, Name: "build", Conclusion: "failure",
				FailedSteps: []model.FailedStep{{Number: 6, Name: "go test",
					Excerpts: []model.Excerpt{{StartLine: 40, Reason: "match", Lines: []string{"--- FAIL"}}}}}}},
			Budget: model.Budget{LimitBytes: 8192, UsedBytes: 500, OmittedLines: 3},
		}},
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" {
		t.Fatalf("conclusion = %q", v.Conclusion)
	}
	if ExitCode(v) != core.Code(1) {
		t.Errorf("exit = %d, want 1", ExitCode(v))
	}
	if len(v.Runs[0].Jobs) != 1 || v.Runs[0].Jobs[0].FailedSteps[0].Excerpts[0].Lines[0] != "--- FAIL" {
		t.Errorf("excerpts not embedded: %+v", v.Runs[0])
	}
	if v.Runs[1].Jobs != nil {
		t.Errorf("success run must carry no jobs")
	}
	if v.Budget.UsedBytes != 500 {
		t.Errorf("budget not aggregated: %+v", v.Budget)
	}
}

func TestWorstOf(t *testing.T) {
	cases := []struct {
		name string
		runs []RunState
		want string
	}{
		{"cancelled beats success", []RunState{completed(1, "a", "success"), completed(2, "b", "cancelled")}, "cancelled"},
		{"failure beats cancelled", []RunState{completed(1, "a", "cancelled"), completed(2, "b", "failure")}, "failure"},
		{"neutral+skipped is success", []RunState{completed(1, "a", "neutral"), completed(2, "b", "skipped")}, "success"},
		{"startup_failure is red", []RunState{completed(1, "a", "startup_failure")}, "failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{polls: [][]RunState{tc.runs}, excerpts: map[int64]*model.Result{}}
			for _, r := range tc.runs {
				if r.Conclusion == "failure" {
					p.excerpts[r.ID] = &model.Result{}
				}
			}
			v, err := Run(context.Background(), p, newClock(), opts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.want {
				t.Errorf("got %q, want %q", v.Conclusion, tc.want)
			}
		})
	}
}

func TestPending(t *testing.T) {
	o := opts()
	o.MaxBlock = 50 * time.Second
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || v.Status != "in_progress" {
		t.Fatalf("got %+v", v)
	}
	if ExitCode(v) != core.CodeNotConcluded {
		t.Errorf("exit = %d, want 124", ExitCode(v))
	}
}

func TestTimedOut(t *testing.T) {
	o := opts()
	o.Timeout = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "timed_out" {
		t.Fatalf("got %+v", v)
	}
	if ExitCode(v) != core.CodeNotConcluded {
		t.Errorf("exit = %d, want 124", ExitCode(v))
	}
}

func TestNoRuns(t *testing.T) {
	o := opts()
	o.StartupGrace = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "no_runs" || ExitCode(v) != core.CodeOK {
		t.Fatalf("got %+v (exit %d)", v, ExitCode(v))
	}
}

func TestNoRunsEmitsEmptyRunsArray(t *testing.T) {
	// Runs must be [] and not null, or `.runs[]` fails in jq.
	o := opts()
	o.StartupGrace = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "no_runs" {
		t.Fatalf("precondition: want no_runs, got %+v", v)
	}
	if v.Runs == nil {
		t.Fatalf("no_runs verdict left Runs nil; want a non-nil empty slice: %+v", v)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"runs":[]`) {
		t.Errorf("runs must serialize as [] not null: %s", b)
	}
}

func TestRunsAppearAfterGrace(t *testing.T) {
	p := &fakePoller{polls: [][]RunState{{}, {completed(1, "ci", "success")}}}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" {
		t.Fatalf("got %+v", v)
	}
}

func TestPollErrorPropagates(t *testing.T) {
	p := &fakePoller{pollErr: core.APIf("boom")}
	_, err := Run(context.Background(), p, newClock(), opts())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeAPI {
		t.Fatalf("got %v, want CodeAPI", err)
	}
}

func TestTransientEmptyAfterRunsDoesNotFalseNoRuns(t *testing.T) {
	// GitHub's run list is eventually consistent: a run can drop out of it again. That
	// must not read as no_runs.
	o := opts()
	o.StartupGrace = 30 * time.Second
	o.MaxBlock = 100 * time.Second
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}, {}}} // then empty forever
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion == "no_runs" {
		t.Fatalf("transient empty after seeing runs must not be no_runs: %+v", v)
	}
	if v.Conclusion != "pending" {
		t.Fatalf("want pending, got %+v", v)
	}
}

func TestTimeoutMeasuredFromIncompleteRun(t *testing.T) {
	// An earlier run of a workflow chain finished long ago. The deadline must count
	// from the run that is still going.
	oldDone := RunState{ID: 1, Name: "build", Status: "completed", Conclusion: "success",
		StartedAt: epoch.Add(-40 * time.Minute)}
	later := RunState{ID: 2, Name: "release", Status: "in_progress", StartedAt: epoch}
	laterDone := RunState{ID: 2, Name: "release", Status: "completed", Conclusion: "success", StartedAt: epoch}
	o := opts() // Timeout 300s — old leg is 40m old, running leg is 0s old
	p := &fakePoller{polls: [][]RunState{{oldDone, later}, {oldDone, laterDone}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" {
		t.Fatalf("must not time out on the old completed leg; got %+v", v)
	}

	p = &fakePoller{polls: [][]RunState{{oldDone, later}}}
	v, err = Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "timed_out" || v.UnfinishedS != 300 || v.ElapsedS != 2700 {
		t.Errorf("got %+v, want timed_out with the run that is going 300s old, 2700s after the first run began", v)
	}
}

func TestQueuedRunDoesNotFalseTimeout(t *testing.T) {
	// A queued run has no start yet. Counted from the zero time, it would be past any
	// deadline.
	queued := RunState{ID: 1, Name: "ci", Status: "queued"} // StartedAt zero
	o := opts()
	o.MaxBlock = 50 * time.Second
	p := &fakePoller{polls: [][]RunState{{queued}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" {
		t.Fatalf("queued run must yield pending, got %+v", v)
	}
}

func TestCancelledBeforePollReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}}}
	v, err := Run(ctx, p, newClock(), opts())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if v.Conclusion != "" {
		t.Errorf("cancelled run must yield no verdict, got %+v", v)
	}
}

func TestCancelledDuringSleepReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clk := newClock()
	clk.onSleep = cancel
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}}}
	_, err := Run(ctx, p, clk, opts())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func inSuite(r RunState, suite int64) RunState {
	r.CheckSuiteID = suite
	return r
}

func suite(id int64, status, concl string) Suite {
	return Suite{ID: id, Status: status, Conclusion: concl, CreatedAt: epoch, HTMLURL: "checks"}
}

// The false green this guards against: every listed run is green while a queued
// run of the same commit is missing from the list. The suite with no listed run
// keeps the verdict open, and the run counts once the list shows it.
func TestUnlistedSuiteBlocksGreenUntilItsRunIsListed(t *testing.T) {
	green := inSuite(completed(1, "lint", "success"), 10)
	p := &fakePoller{
		polls: [][]RunState{{green}, {green}, {green, inSuite(completed(2, "build", "success"), 20)}},
		suites: [][]Suite{
			{suite(10, "completed", "success"), suite(20, "queued", "")},
			{suite(10, "completed", "success"), suite(20, "in_progress", "")},
			{suite(10, "completed", "success"), suite(20, "completed", "success")},
		},
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" || len(v.Runs) != 2 || v.Note != "" {
		t.Fatalf("want success over the 2 listed runs with no note, got %+v", v)
	}
	if p.suiteCalls != 3 {
		t.Errorf("suite calls = %d, want 3 (one per poll whose listed runs had all completed)", p.suiteCalls)
	}
}

// When the call ends first, the verdict names the unlisted run and says why it
// has no id.
func TestUnlistedSuiteIsReportedAsPending(t *testing.T) {
	o := opts()
	o.MaxBlock = 30 * time.Second
	p := &fakePoller{
		polls:  [][]RunState{{inSuite(completed(1, "lint", "success"), 10)}},
		suites: [][]Suite{{suite(10, "completed", "success"), suite(20, "queued", "")}},
	}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || ExitCode(v) != core.CodeNotConcluded {
		t.Fatalf("want pending/124, got %+v (exit %d)", v, ExitCode(v))
	}
	if len(v.Runs) != 2 {
		t.Fatalf("want the listed run and the unlisted one, got %+v", v.Runs)
	}
	u := v.Runs[1]
	if !u.Unlisted || u.ID != 0 || u.Status != "queued" || u.HTMLURL != "checks" || !strings.Contains(u.Name, "check suite 20") {
		t.Errorf("unlisted run = %+v", u)
	}
	if !strings.Contains(v.Note, "run list did not return 1 run") {
		t.Errorf("note = %q", v.Note)
	}
}

// An empty run list is not "nothing triggered" while a suite exists: the grace
// window must not end in no_runs (exit 0).
func TestEmptyRunListWithSuiteIsNotNoRuns(t *testing.T) {
	o := opts()
	o.StartupGrace = 30 * time.Second
	o.MaxBlock = 100 * time.Second
	p := &fakePoller{polls: [][]RunState{{}}, suites: [][]Suite{{suite(20, "queued", "")}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" {
		t.Fatalf("want pending, got %+v", v)
	}
}

// A suite that completed red with no listed run makes the verdict red. There is
// no run id to fetch logs for, so Excerpts is not asked and the note points at
// the checks page.
func TestUnlistedFailedSuiteIsRedWithoutExcerpts(t *testing.T) {
	p := &fakePoller{
		polls:  [][]RunState{{inSuite(completed(1, "lint", "success"), 10)}},
		suites: [][]Suite{{suite(10, "completed", "success"), suite(20, "completed", "failure")}},
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || ExitCode(v) != core.Code(1) {
		t.Fatalf("want failure/1, got %+v", v)
	}
	if len(p.excerptCalls) != 0 {
		t.Errorf("Excerpts asked for %v; an unlisted run has no id", p.excerptCalls)
	}
	if !strings.Contains(v.Note, "check suite 20") || !strings.Contains(v.Note, "see checks") {
		t.Errorf("note = %q", v.Note)
	}
}

// The suites cost an API call, so they are read only when the run list alone
// would end the wait.
func TestSuitesNotAskedWhileAListedRunIsUnfinished(t *testing.T) {
	o := opts()
	o.MaxBlock = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{running(1, "ci")}}, suites: [][]Suite{{suite(20, "queued", "")}}}
	if _, err := Run(context.Background(), p, newClock(), o); err != nil {
		t.Fatal(err)
	}
	if p.suiteCalls != 0 {
		t.Errorf("suite calls = %d, want 0", p.suiteCalls)
	}
}

func TestSuiteErrorPropagates(t *testing.T) {
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "success")}}, suiteErr: core.APIf("boom")}
	_, err := Run(context.Background(), p, newClock(), opts())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeAPI {
		t.Fatalf("got %v, want CodeAPI", err)
	}
}

// from says what started a run: see current.Of.
func from(r RunState, workflow int64, event string) RunState {
	r.WorkflowID, r.Event = workflow, event
	return r
}

// A label or an edited title starts a second run of a workflow on the same commit,
// and GitHub keeps both. wait exited 1 on the older red run after the newer one had
// passed, while GitHub let the pull request merge (glyph-livefire pull request 230,
// 2026-12-20).
func TestNewestRunOfAWorkflowAndEventDecides(t *testing.T) {
	const gate, ci = 100, 200
	for _, tc := range []struct {
		name       string
		runs       []RunState
		conclusion string
		counted    []int64 // the ids of the runs in the verdict
		note       string
	}{
		{"an older red run does not count once a newer run passed",
			[]RunState{from(completed(2, "gate", "success"), gate, "pull_request"), from(completed(1, "gate", "failure"), gate, "pull_request")},
			"success", []int64{2}, "1 older run(s)"},
		{"a newer red run decides over an older green one",
			[]RunState{from(completed(1, "gate", "success"), gate, "pull_request"), from(completed(2, "gate", "failure"), gate, "pull_request")},
			"failure", []int64{2}, "1 older run(s)"},
		{"only the newest of three counts",
			[]RunState{from(completed(3, "gate", "success"), gate, "pull_request"), from(completed(2, "gate", "failure"), gate, "pull_request"),
				from(completed(1, "gate", "cancelled"), gate, "pull_request")},
			"success", []int64{3}, "2 older run(s)"},
		{"an older run that was re-run is not waited for",
			[]RunState{from(completed(2, "gate", "success"), gate, "pull_request"), from(running(1, "gate"), gate, "pull_request")},
			"success", []int64{2}, "1 older run(s)"},
		{"a run that another event started counts beside it",
			[]RunState{from(completed(2, "gate", "success"), gate, "pull_request"), from(completed(1, "gate", "failure"), gate, "push")},
			"failure", []int64{2, 1}, ""},
		{"a run of another workflow counts beside it",
			[]RunState{from(completed(2, "gate", "success"), gate, "pull_request"), from(completed(1, "gate", "failure"), ci, "pull_request")},
			"failure", []int64{2, 1}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{polls: [][]RunState{tc.runs}, excerpts: map[int64]*model.Result{1: {}, 2: {}}}
			v, err := Run(context.Background(), p, newClock(), opts())
			if err != nil {
				t.Fatal(err)
			}
			var counted []int64
			for _, r := range v.Runs {
				counted = append(counted, r.ID)
			}
			if v.Conclusion != tc.conclusion || !slices.Equal(counted, tc.counted) {
				t.Errorf("got %s over the runs %v, want %s over %v", v.Conclusion, counted, tc.conclusion, tc.counted)
			}
			if tc.note == "" && v.Note != "" || !strings.Contains(v.Note, tc.note) {
				t.Errorf("note = %q, want %q in it", v.Note, tc.note)
			}
			for _, id := range p.excerptCalls {
				if !slices.Contains(tc.counted, id) {
					t.Errorf("asked for the log of run %d, which does not count", id)
				}
			}
		})
	}
}

// The newer run is what the wait is for: the older red run must not end it early.
func TestAReplacedRedRunDoesNotEndTheWait(t *testing.T) {
	old := from(completed(1, "gate", "failure"), 100, "pull_request")
	o := opts()
	o.MaxBlock = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{from(running(2, "gate"), 100, "pull_request"), old}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || len(v.Runs) != 1 || v.Runs[0].ID != 2 || !strings.Contains(v.Note, "1 older run(s)") {
		t.Errorf("got %+v, want pending on run 2 alone, with the note", v)
	}
	if len(p.excerptCalls) != 0 {
		t.Errorf("asked for the log of %v before the newer run finished", p.excerptCalls)
	}
}

// A replaced run is in the run list, so its check suite is not a run the list
// failed to return: it must not come back as an unlisted run, red or unfinished.
func TestTheSuiteOfAReplacedRunIsNotUnlisted(t *testing.T) {
	newer := inSuite(from(completed(2, "gate", "success"), 100, "pull_request"), 20)
	for _, tc := range []struct {
		name  string
		older RunState
		suite Suite
	}{
		{"a red one", inSuite(from(completed(1, "gate", "failure"), 100, "pull_request"), 10), suite(10, "completed", "failure")},
		{"one that was re-run", inSuite(from(running(1, "gate"), 100, "pull_request"), 10), suite(10, "in_progress", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{
				polls:  [][]RunState{{newer, tc.older}},
				suites: [][]Suite{{suite(20, "completed", "success"), tc.suite}},
			}
			v, err := Run(context.Background(), p, newClock(), opts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != "success" || len(v.Runs) != 1 || v.Runs[0].ID != 2 || v.Runs[0].Unlisted {
				t.Fatalf("got %+v, want success over run 2 alone", v)
			}
			if p.suiteCalls != 1 || strings.Contains(v.Note, "run list did not return") {
				t.Errorf("suite calls = %d, note = %q: want the suites read once and no unlisted run", p.suiteCalls, v.Note)
			}
		})
	}
}

// A suite that no listed run reports into still counts beside the newest runs.
func TestAnUnlistedSuiteCountsBesideAReplacedRun(t *testing.T) {
	p := &fakePoller{
		polls: [][]RunState{{inSuite(from(completed(2, "gate", "success"), 100, "pull_request"), 20),
			inSuite(from(completed(1, "gate", "failure"), 100, "pull_request"), 10)}},
		suites: [][]Suite{{suite(10, "completed", "failure"), suite(20, "completed", "success"), suite(30, "completed", "failure")}},
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || len(v.Runs) != 2 || !v.Runs[1].Unlisted || !strings.Contains(v.Runs[1].Name, "check suite 30") {
		t.Fatalf("got %+v, want a failure from the unlisted suite 30", v)
	}
	if !strings.Contains(v.Note, "1 older run(s)") || !strings.Contains(v.Note, "run list did not return 1 run") {
		t.Errorf("note = %q, want both the replaced run and the unlisted one", v.Note)
	}
}

func TestPollIntervalWidensWithTheWait(t *testing.T) {
	cases := []struct {
		waited time.Duration
		want   time.Duration
	}{
		{0, 10 * time.Second},
		{2*time.Minute - time.Second, 10 * time.Second},
		{2 * time.Minute, 30 * time.Second},
		{10*time.Minute - time.Second, 30 * time.Second},
		{10 * time.Minute, time.Minute},
		{3 * time.Hour, time.Minute},
	}
	for _, tc := range cases {
		if got := pollInterval(tc.waited); got != tc.want {
			t.Errorf("pollInterval(%s) = %s, want %s", tc.waited, got, tc.want)
		}
	}
}

func sleepsOf(t *testing.T, started time.Time, interval time.Duration) []time.Duration {
	t.Helper()
	clk := newClock()
	run := running(1, "ci")
	run.StartedAt = started
	o := opts()
	o.Interval, o.Timeout = interval, 24*time.Hour
	v, err := Run(context.Background(), &fakePoller{polls: [][]RunState{{run}}}, clk, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" {
		t.Fatalf("conclusion = %q, want pending", v.Conclusion)
	}
	return clk.slept
}

func repeat(d time.Duration, n int) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = d
	}
	return out
}

func TestRunWithoutIntervalPollsByTheAgeOfTheRuns(t *testing.T) {
	fresh := sleepsOf(t, epoch, 0)
	if want := append(repeat(10*time.Second, 12), repeat(30*time.Second, 14)...); !slices.Equal(fresh, want) {
		t.Errorf("fresh run: slept %v, want %v", fresh, want)
	}
	old := sleepsOf(t, epoch.Add(-15*time.Minute), 0)
	if want := repeat(time.Minute, 9); !slices.Equal(old, want) {
		t.Errorf("old run: slept %v, want %v", old, want)
	}
}

func TestRunWithIntervalKeepsIt(t *testing.T) {
	got := sleepsOf(t, epoch.Add(-15*time.Minute), 10*time.Second)
	if want := repeat(10*time.Second, 54); !slices.Equal(got, want) {
		t.Errorf("slept %v, want %v", got, want)
	}
}

func TestRunBeforeAnyRunIsListedPollsByTheAgeOfTheCall(t *testing.T) {
	clk := newClock()
	o := opts()
	o.Interval = 0
	v, err := Run(context.Background(), &fakePoller{polls: [][]RunState{{}}}, clk, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "no_runs" {
		t.Fatalf("conclusion = %q, want no_runs", v.Conclusion)
	}
	if want := repeat(10*time.Second, 6); !slices.Equal(clk.slept, want) {
		t.Errorf("slept %v, want %v", clk.slept, want)
	}
}

// A rate limit ends no wait by itself: Run sleeps until the reset and polls on.
// cifail exited 3 here on 2026-12-15, with the account's quota used up.
func TestRateLimitSleepsUntilReset(t *testing.T) {
	clk := newClock()
	p := &fakePoller{
		polls: [][]RunState{{running(1, "ci")}, {completed(1, "ci", "success")}},
		clk:   clk, limitFrom: epoch.Add(5 * time.Second), limitTo: epoch.Add(200 * time.Second),
	}
	v, err := Run(context.Background(), p, clk, opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" {
		t.Errorf("conclusion = %q, want success", v.Conclusion)
	}
	if want := []time.Duration{10 * time.Second, 191 * time.Second}; !slices.Equal(clk.slept, want) {
		t.Errorf("slept = %v, want %v", clk.slept, want)
	}
	if p.refused != 1 {
		t.Errorf("asked GitHub %d times under the limit, want 1", p.refused)
	}
}

// --pr and --run resolve through the API, so the limit can hit before any run is
// known.
func TestRateLimitBeforeTarget(t *testing.T) {
	clk := newClock()
	p := &fakePoller{
		polls: [][]RunState{{completed(1, "ci", "success")}},
		clk:   clk, limitTo: epoch.Add(100 * time.Second),
	}
	v, err := Run(context.Background(), p, clk, opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" || v.SHA != "sha" {
		t.Errorf("got %q for %q, want success for sha", v.Conclusion, v.SHA)
	}
}

// A red verdict needs the failed run's log, so a limit there delays the verdict.
func TestRateLimitDuringExcerpts(t *testing.T) {
	clk := newClock()
	p := &fakePoller{
		polls:    [][]RunState{{running(1, "ci")}, {completed(1, "ci", "failure")}},
		excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
	}
	lp := &limitedExcerpts{fakePoller: p, clk: clk, until: epoch.Add(60 * time.Second)}
	v, err := Run(context.Background(), lp, clk, opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || len(v.Runs[0].Jobs) != 1 {
		t.Errorf("got %+v, want a failure with its job", v)
	}
}

type limitedExcerpts struct {
	*fakePoller
	clk   *fakeClock
	until time.Time
}

func (p *limitedExcerpts) Excerpts(ctx context.Context, id int64) (*model.Result, error) {
	if p.clk.Now().Before(p.until) {
		return nil, &core.RateLimitError{Err: core.APIf("rate limit"), ResetAt: p.until}
	}
	return p.fakePoller.Excerpts(ctx, id)
}

// A reset past the per-call ceiling or the deadline ends the call the way an
// unfinished run does, and the note says when GitHub answers again.
func TestRateLimitOutlastsTheCall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    string
		elapsed int
	}{
		{"the ceiling comes first", time.Hour, "pending", 540},
		{"the deadline comes first", 300 * time.Second, "timed_out", 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			p := &fakePoller{
				polls: [][]RunState{{running(1, "ci")}},
				clk:   clk, limitFrom: epoch.Add(5 * time.Second), limitTo: epoch.Add(50 * time.Minute),
			}
			o := opts()
			o.Timeout = tc.timeout
			v, err := Run(context.Background(), p, clk, o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.want || v.ElapsedS != tc.elapsed || len(v.Runs) != 1 {
				t.Errorf("got %+v, want %s after %ds with the run last seen", v, tc.want, tc.elapsed)
			}
			if !strings.Contains(v.Note, "2026-07-03T00:50:00Z") {
				t.Errorf("note = %q, want the reset time", v.Note)
			}
			if ExitCode(v) != core.CodeNotConcluded {
				t.Errorf("exit = %d, want %d", ExitCode(v), core.CodeNotConcluded)
			}
		})
	}
}

// scriptedPoller fails its polls by a script: each entry is the error of one Runs
// call (nil answers with runs), and the last entry repeats.
type scriptedPoller struct {
	*fakePoller
	script []error
	calls  int
}

func (p *scriptedPoller) Runs(ctx context.Context) ([]RunState, error) {
	err := p.script[min(p.calls, len(p.script)-1)]
	p.calls++
	if err != nil {
		return nil, err
	}
	return p.fakePoller.Runs(ctx)
}

func errsN(err error, n int) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

var errBadGateway = &core.TransientError{Err: core.APIf("502 Bad Gateway")}

func TestTransientFailuresInARowEndTheWait(t *testing.T) {
	p := &scriptedPoller{fakePoller: &fakePoller{}, script: []error{errBadGateway}}
	_, err := Run(context.Background(), p, newClock(), opts())
	if core.ExitCode(err) != int(core.CodeAPI) {
		t.Fatalf("err = %v, want the API error", err)
	}
	if want := MaxFailedPolls + 1; p.calls != want {
		t.Errorf("polled %d times, want %d", p.calls, want)
	}
}

func TestASuccessfulPollRestartsTheFailureCount(t *testing.T) {
	script := append(errsN(errBadGateway, MaxFailedPolls), nil)
	script = append(script, errsN(errBadGateway, MaxFailedPolls)...)
	p := &scriptedPoller{
		fakePoller: &fakePoller{polls: [][]RunState{{running(1, "ci")}, {completed(1, "ci", "success")}}},
		script:     append(script, nil),
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" {
		t.Errorf("got %+v, want success", v)
	}
}

func TestPendingAfterAFailedPollSaysSo(t *testing.T) {
	o := opts()
	o.MaxBlock = 15 * time.Second
	p := &scriptedPoller{fakePoller: &fakePoller{polls: [][]RunState{{running(1, "ci")}}},
		script: []error{nil, errBadGateway}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || len(v.Runs) != 1 || !strings.Contains(v.Note, "502 Bad Gateway") {
		t.Errorf("got %+v, want pending with the run last seen and the failure in the note", v)
	}
}

// logless answers Excerpts with a result and an error side by side until fixed.
type logless struct {
	*fakePoller
	clk   *fakeClock
	err   error
	fixed time.Time
	calls int
}

func (p *logless) Excerpts(context.Context, int64) (*model.Result, error) {
	p.calls++
	res := &model.Result{Jobs: []model.Job{{ID: 9, Name: "build"}}}
	if p.fixed.IsZero() || p.clk.Now().Before(p.fixed) {
		res.Note = "no log excerpts"
		return res, p.err
	}
	return res, nil
}

func TestRedRunWithoutItsLog(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		fixed    time.Duration // after the call started; 0 = never
		maxBlock time.Duration
		calls    int
		note     string
	}{
		{"a log that is gone is not asked for again", core.APIf("410 Gone"), 0, time.Hour, 1, "ci: no log excerpts"},
		{"a log that fails once is asked for again", errBadGateway, 5 * time.Second, time.Hour, 2, ""},
		{"a log that keeps failing leaves the run red", errBadGateway, 0, time.Hour, MaxFailedPolls + 1, "ci: no log excerpts"},
		{"the call's ceiling does not hide a known red", errBadGateway, 0, 15 * time.Second, 3, "ci: no log excerpts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			p := &logless{fakePoller: &fakePoller{polls: [][]RunState{{completed(1, "ci", "failure")}}}, clk: clk, err: tc.err}
			if tc.fixed > 0 {
				p.fixed = epoch.Add(tc.fixed)
			}
			o := opts()
			o.MaxBlock = tc.maxBlock
			v, err := Run(context.Background(), p, clk, o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != "failure" || ExitCode(v) != core.Code(1) || len(v.Runs[0].Jobs) != 1 {
				t.Errorf("got %+v, want a failure with its job", v)
			}
			if v.Note != tc.note || p.calls != tc.calls {
				t.Errorf("note = %q after %d tries, want %q after %d", v.Note, p.calls, tc.note, tc.calls)
			}
		})
	}
}

// The run list fails after the log did, so no later poll gets as far as the log.
func TestAnOutageDoesNotHideAKnownRed(t *testing.T) {
	limit := &core.RateLimitError{Err: core.APIf("rate limit"), ResetAt: epoch.Add(time.Hour)}
	red := []RunState{completed(1, "ci", "failure")}
	for _, tc := range []struct {
		name       string
		runs       [][]RunState
		script     []error
		maxBlock   time.Duration
		conclusion string
	}{
		{"the limit of failed polls", [][]RunState{red}, []error{nil, errBadGateway}, time.Hour, "failure"},
		{"the call's ceiling", [][]RunState{red}, []error{nil, errBadGateway}, 15 * time.Second, "failure"},
		{"a rate limit past the ceiling", [][]RunState{red}, []error{nil, limit}, 15 * time.Second, "failure"},
		{"a rerun since then", [][]RunState{red, {running(1, "ci")}}, []error{nil, nil, errBadGateway}, 25 * time.Second, "pending"},
		{"a rerun that is green and lacks a check", [][]RunState{red, {completed(1, "ci", "success")}}, []error{nil}, 25 * time.Second, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &scriptedPoller{fakePoller: &fakePoller{polls: tc.runs, missing: []MissingChecks{{Base: "main", Names: []string{"build"}}}}, script: tc.script}
			o := opts()
			o.MaxBlock = tc.maxBlock
			v, err := Run(context.Background(), &loglessOutage{p}, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion {
				t.Errorf("got %+v, want %s", v, tc.conclusion)
			}
		})
	}
}

type loglessOutage struct{ *scriptedPoller }

func (*loglessOutage) Excerpts(context.Context, int64) (*model.Result, error) {
	return &model.Result{Note: "no log excerpts"}, errBadGateway
}

// startedAgain answers the first n requests for the log of run id as the command does
// for a run that is not the red one any more: someone started it again after the poll
// listed it as failed. The run is queued then, or as is. With a negative n it never stops.
type startedAgain struct {
	*fakePoller
	id int64
	n  int
	is *core.StartedAgainError
}

func (p *startedAgain) Excerpts(ctx context.Context, id int64) (*model.Result, error) {
	if id != p.id || p.n == 0 {
		return p.fakePoller.Excerpts(ctx, id)
	}
	p.n--
	p.logAsked(id)
	if p.is != nil {
		return nil, p.is
	}
	return nil, againErr("queued", "")
}

// A rerun between the poll and the request for the log ended the wait with the error of
// that request, which the command turned into exit 1: the code of a red CI, for a run
// that was going (found in the review of cifail#98, 2026-12-24).
func TestARedRunStartedAgainBeforeItsLogIsWaitedFor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		end        string
		conclusion string
		exit       core.Code
		jobs       int
		asked      []int64
	}{
		{"the new attempt passes", "success", "success", core.CodeOK, 0, []int64{1}},
		{"the new attempt fails", "failure", "failure", core.Code(1), 1, []int64{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &startedAgain{id: 1, n: 1, fakePoller: &fakePoller{
				polls:    [][]RunState{{completed(1, "ci", "failure")}, {running(1, "ci")}, {completed(1, "ci", tc.end)}},
				excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
			}}
			v, err := Run(context.Background(), p, newClock(), opts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Status != "completed" || v.Conclusion != tc.conclusion || ExitCode(v) != tc.exit || len(v.Runs[0].Jobs) != tc.jobs {
				t.Errorf("got %+v (exit %d), want %s with %d job(s)", v, ExitCode(v), tc.conclusion, tc.jobs)
			}
			if !slices.Equal(p.excerptCalls, tc.asked) {
				t.Errorf("asked for the logs of %v, want %v", p.excerptCalls, tc.asked)
			}
		})
	}
}

// The commit is red by run 1 whatever the rerun of run 2 does, and the wait still goes
// on: a verdict reports runs that have finished.
func TestOneOfTwoRedRunsStartedAgainIsWaitedFor(t *testing.T) {
	red := completed(1, "ci", "failure")
	p := &startedAgain{id: 2, n: 1, fakePoller: &fakePoller{
		polls:    [][]RunState{{red, completed(2, "lint", "failure")}, {red, running(2, "lint")}, {red, completed(2, "lint", "success")}},
		excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
	}}
	clk := newClock()
	v, err := Run(context.Background(), p, clk, opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || len(v.Runs[0].Jobs) != 1 || v.Runs[1].Conclusion != "success" {
		t.Errorf("got %+v, want the failure of run 1 with its job, beside the new attempt of run 2", v)
	}
	if len(clk.slept) != 2 {
		t.Errorf("slept %v, want the two polls that the new attempt took", clk.slept)
	}
	// The log of run 1 is read again with the last poll: run 1 can be started again too.
	if want := []int64{1, 2, 1}; !slices.Equal(p.excerptCalls, want) {
		t.Errorf("asked for the logs of %v, want %v", p.excerptCalls, want)
	}
}

// The wait that goes on has the limits of any other. The run list here never shows the
// rerun, so every poll finds the run started again.
func TestARunStartedAgainEndsTheCallAtItsCeiling(t *testing.T) {
	old := completed(1, "ci", "failure")
	old.StartedAt = epoch.Add(-time.Hour) // longer ago than the deadline allows
	p := &startedAgain{id: 1, n: -1, fakePoller: &fakePoller{polls: [][]RunState{{old}}}}
	clk := newClock()
	o := opts()
	o.MaxBlock = 30 * time.Second
	v, err := Run(context.Background(), p, clk, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || ExitCode(v) != core.CodeNotConcluded {
		t.Fatalf("got %+v (exit %d), want pending and 124", v, ExitCode(v))
	}
	if r := v.Runs[0]; r.Status != "queued" || r.Conclusion != "" {
		t.Errorf("run = %+v, want it queued, as GitHub gave it", r)
	}
	if want := repeat(10*time.Second, 3); !slices.Equal(clk.slept, want) || len(p.excerptCalls) != 4 {
		t.Errorf("slept %v and asked for the log %d times, want %v and once per poll", clk.slept, len(p.excerptCalls), want)
	}
}

// --timeout counts from the start of the new attempt, as it does for a rerun that the
// run list shows.
func TestTheDeadlineCountsFromTheAttemptThatIsGoing(t *testing.T) {
	old := completed(1, "ci", "failure")
	old.StartedAt = epoch.Add(-time.Hour)
	again := running(1, "ci")
	again.StartedAt = epoch.Add(5 * time.Second)
	p := &startedAgain{id: 1, n: 1, fakePoller: &fakePoller{polls: [][]RunState{{old}, {again}}}}
	clk := newClock()
	o := opts()
	o.Timeout = time.Minute
	v, err := Run(context.Background(), p, clk, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "timed_out" || v.ElapsedS != 65 {
		t.Errorf("got %+v, want timed_out 65 seconds into the new attempt", v)
	}
}

// The log could not be fetched at one poll, and at the next the run had been started
// again. The red verdict kept from the first poll answers for an attempt that is over.
func TestARunStartedAgainDropsTheVerdictKeptForAnOutage(t *testing.T) {
	p := &againAfterAFailedLog{scriptedPoller: &scriptedPoller{
		fakePoller: &fakePoller{polls: [][]RunState{{completed(1, "ci", "failure")}}},
		script:     []error{nil, nil, errBadGateway},
	}}
	o := opts()
	o.MaxBlock = 25 * time.Second
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || v.Runs[0].Status != "queued" {
		t.Errorf("got %+v, want pending on the queued run", v)
	}
}

type againAfterAFailedLog struct {
	*scriptedPoller
	asked int
}

func (p *againAfterAFailedLog) Excerpts(context.Context, int64) (*model.Result, error) {
	p.asked++
	if p.asked == 1 {
		return &model.Result{Note: "no log excerpts"}, errBadGateway
	}
	return nil, againErr("queued", "")
}

// A run can also be started again after the request that Excerpts makes for it, while
// its jobs and its log are read. The result then looked like that of a red run, and the
// wait ended with exit 1 (found in the review of cifail#100, 2026-12-24).
func TestARedRunStartedAgainWhileItIsReadIsWaitedFor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		end        string
		conclusion string
		exit       core.Code
		jobs       int
		asked      []string
	}{
		{"the new attempt passes", "success", "success", core.CodeOK, 0, []string{"log 1", "recheck 1"}},
		{"the new attempt fails", "failure", "failure", core.Code(1), 1, []string{"log 1", "recheck 1", "log 1", "recheck 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{
				polls:    [][]RunState{{completed(1, "ci", "failure")}, {running(1, "ci")}, {completed(1, "ci", tc.end)}},
				excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
				rechecks: []error{againErr("queued", "")},
			}
			v, err := Run(context.Background(), p, newClock(), opts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Status != "completed" || v.Conclusion != tc.conclusion || ExitCode(v) != tc.exit || len(v.Runs[0].Jobs) != tc.jobs {
				t.Errorf("got %+v (exit %d), want %s with %d job(s)", v, ExitCode(v), tc.conclusion, tc.jobs)
			}
			if !slices.Equal(p.asked, tc.asked) {
				t.Errorf("asked %q, want %q", p.asked, tc.asked)
			}
		})
	}
}

// Run 1 is started again while the log of run 2 is read. Its own log was read before
// that, so a question right after its own log would have come too early.
func TestARedRunStartedAgainWhileTheLogOfAnotherIsReadIsWaitedFor(t *testing.T) {
	two := completed(2, "lint", "failure")
	p := &fakePoller{
		polls: [][]RunState{{completed(1, "ci", "failure"), two}, {running(1, "ci"), two}, {completed(1, "ci", "success"), two}},
		excerpts: map[int64]*model.Result{
			1: {Jobs: []model.Job{{ID: 8, Name: "build"}}},
			2: {Jobs: []model.Job{{ID: 9, Name: "vet"}}},
		},
		rechecks: []error{againErr("queued", "")},
	}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || v.Runs[0].Conclusion != "success" || v.Runs[0].Jobs != nil || len(v.Runs[1].Jobs) != 1 {
		t.Errorf("got %+v, want the new attempt of run 1 beside the failure of run 2 with its job", v)
	}
	if want := []string{"log 1", "log 2", "recheck 1", "log 2", "recheck 2"}; !slices.Equal(p.asked, want) {
		t.Errorf("asked %q, want %q", p.asked, want)
	}
}

// The run list shows the attempt that failed, and the run, asked by its id, has finished
// in a newer one. The command ended with exit 1 and the error that the run did not fail.
// That the list falls this far behind is read off the code, and not measured.
func TestARunThatFinishedAgainIsLeftToTheNextPoll(t *testing.T) {
	red := []RunState{completed(1, "ci", "failure")}
	for _, tc := range []struct {
		name       string
		polls      [][]RunState
		conclusion string
		exit       core.Code
	}{
		{"the list catches up", [][]RunState{red, {completed(1, "ci", "success")}}, "success", core.CodeOK},
		{"the list stays behind until the call's ceiling", [][]RunState{red}, "pending", core.CodeNotConcluded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &startedAgain{id: 1, n: -1, is: againErr("completed", "success"), fakePoller: &fakePoller{polls: tc.polls}}
			o := opts()
			o.MaxBlock = 30 * time.Second
			v, err := Run(context.Background(), p, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion || ExitCode(v) != tc.exit {
				t.Errorf("got %+v (exit %d), want %s", v, ExitCode(v), tc.conclusion)
			}
			if r := v.Runs[0]; r.Status != "completed" || r.Conclusion != "success" {
				t.Errorf("run = %+v, want it as GitHub gave it by its id: completed, success", r)
			}
		})
	}
}

// GitHub does not always answer the request that asks about a run once more. The verdict
// is in hand by then, with its log, and no failure of that request takes it away.
func TestARecheckThatFailsLeavesTheVerdict(t *testing.T) {
	limit := &core.RateLimitError{Err: core.APIf("rate limit"), ResetAt: epoch.Add(time.Hour)}
	for _, tc := range []struct {
		name     string
		rechecks []error
		maxBlock time.Duration
		asked    int
	}{
		{"a failure that can pass is asked about again", []error{errBadGateway}, time.Hour, 2},
		{"a failure that stays ends the wait after the limit", errsN(errBadGateway, MaxFailedPolls+2), time.Hour, MaxFailedPolls + 1},
		{"a rate limit past the call's ceiling", errsN(limit, 3), 15 * time.Second, 2},
		{"a failure that cannot pass is not asked about again", []error{core.APIf("404")}, time.Hour, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{
				polls:    [][]RunState{{completed(1, "ci", "failure")}},
				excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
				rechecks: tc.rechecks,
			}
			o := opts()
			o.MaxBlock = tc.maxBlock
			v, err := Run(context.Background(), p, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != "failure" || ExitCode(v) != core.Code(1) || len(v.Runs[0].Jobs) != 1 || v.Note != "" {
				t.Errorf("got %+v, want a failure with its job and no note", v)
			}
			if len(p.recheckCalls) != tc.asked {
				t.Errorf("asked about the run %d times, want %d", len(p.recheckCalls), tc.asked)
			}
		})
	}
}

// The verdict kept after a failed Recheck answers for the attempt that was read. Once the
// run is found started again, the wait must not fall back on it.
func TestARunFoundStartedAgainDropsTheVerdictKeptForAFailedRecheck(t *testing.T) {
	p := &scriptedPoller{
		fakePoller: &fakePoller{
			polls:    [][]RunState{{completed(1, "ci", "failure")}},
			excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
			rechecks: []error{errBadGateway, againErr("queued", "")},
		},
		script: []error{nil, nil, errBadGateway},
	}
	o := opts()
	o.MaxBlock = 25 * time.Second
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || v.Runs[0].Status != "queued" {
		t.Errorf("got %+v, want pending on the queued run", v)
	}
}

type interruptedRecheck struct {
	*fakePoller
	cancel context.CancelFunc
}

func (p *interruptedRecheck) Recheck(context.Context, model.Run) error {
	p.cancel()
	return core.APIf("GET the run: context canceled")
}

// The request that a Ctrl-C ends returns an error that is not transient, like one that
// cannot pass. Without a look at ctx the command printed the verdict and exited 1.
func TestCancelledDuringRecheckReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &interruptedRecheck{cancel: cancel, fakePoller: &fakePoller{
		polls:    [][]RunState{{completed(1, "ci", "failure")}},
		excerpts: map[int64]*model.Result{1: {Jobs: []model.Job{{ID: 9, Name: "build"}}}},
	}}
	if _, err := Run(ctx, p, newClock(), opts()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// finishing lists one run, which is going until the clock reaches done.
type finishing struct {
	*fakePoller
	clk  *fakeClock
	done time.Time
}

func (p *finishing) Runs(context.Context) ([]RunState, error) {
	if p.clk.Now().Before(p.done) {
		return []RunState{running(1, "ci")}, nil
	}
	return []RunState{completed(1, "ci", "success")}, nil
}

// MaxBlock is what `--max-block` sets. A call returned pending after 9 minutes whatever
// the deadline was, and 822 of the 3,261 calls of one week ended that way (2026-12-17
// to 24, counted for projects task t-1c3j).
func TestMaxBlockIsHowLongOneCallWaits(t *testing.T) {
	for _, tc := range []struct {
		name       string
		maxBlock   time.Duration
		timeout    time.Duration
		conclusion string
		elapsed    int
	}{
		{"the default returns pending after 9 minutes", DefaultMaxBlock, 2 * time.Hour, "pending", 540},
		{"a longer one waits for a run that takes 20 minutes", 30 * time.Minute, 2 * time.Hour, "success", 1200},
		{"a longer one returns pending when it has passed", 15 * time.Minute, 2 * time.Hour, "pending", 900},
		{"the deadline still ends the call when it comes first", 30 * time.Minute, 12 * time.Minute, "timed_out", 720},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			p := &finishing{fakePoller: &fakePoller{}, clk: clk, done: epoch.Add(20 * time.Minute)}
			o := opts()
			o.Interval, o.MaxBlock, o.Timeout = 0, tc.maxBlock, tc.timeout
			v, err := Run(context.Background(), p, clk, o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion || v.ElapsedS != tc.elapsed {
				t.Errorf("got %s after %ds, want %s after %ds", v.Conclusion, v.ElapsedS, tc.conclusion, tc.elapsed)
			}
			if waited := int(clk.Now().Sub(epoch).Seconds()); waited != tc.elapsed {
				t.Errorf("the call took %ds, want %ds", waited, tc.elapsed)
			}
		})
	}
}

// The least `--max-block` is the startup grace. A call that long says that a commit has
// no runs. A shorter one ends pending, and so does the same call run again, because each
// call counts the grace from its own start: two calls with `--max-block 15s` both printed
// `pending · 0 runs` for a commit of cifail that has no run (9e2b56a, 2026-12-24).
func TestACallShorterThanTheStartupGraceNeverSaysNoRuns(t *testing.T) {
	grace := opts().StartupGrace
	for _, tc := range []struct {
		maxBlock   time.Duration
		conclusion string
	}{
		{grace, "no_runs"},
		{grace - time.Second, "pending"},
	} {
		t.Run(tc.maxBlock.String(), func(t *testing.T) {
			o := opts()
			o.Interval, o.MaxBlock = 0, tc.maxBlock
			v, err := Run(context.Background(), &fakePoller{polls: [][]RunState{{}}}, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion {
				t.Errorf("conclusion = %q, want %q", v.Conclusion, tc.conclusion)
			}
		})
	}
}

// With the default ceiling a reset 50 minutes away ends the call (see
// TestRateLimitOutlastsTheCall). A longer ceiling sleeps until the reset and polls on.
func TestALongerMaxBlockSleepsThroughARateLimit(t *testing.T) {
	clk := newClock()
	p := &fakePoller{
		polls: [][]RunState{{running(1, "ci")}, {completed(1, "ci", "success")}},
		clk:   clk, limitFrom: epoch.Add(5 * time.Second), limitTo: epoch.Add(50 * time.Minute),
	}
	o := opts()
	o.MaxBlock, o.Timeout = time.Hour, 2*time.Hour
	v, err := Run(context.Background(), p, clk, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "success" {
		t.Errorf("conclusion = %q, want success", v.Conclusion)
	}
	if want := []time.Duration{10 * time.Second, 50*time.Minute - 9*time.Second}; !slices.Equal(clk.slept, want) {
		t.Errorf("slept = %v, want %v", clk.slept, want)
	}
}

func job(id int64, name, status string) JobState {
	return JobState{ID: id, Name: name, Status: status, HTMLURL: "job"}
}

func queued(id int64, name string) RunState {
	return RunState{ID: id, Name: name, Status: "queued"}
}

// A call that ended pending named the runs and not the job each waited for, and 599
// calls of one week were followed by a look at the jobs through gh (2026-12-17 to 24,
// counted for projects task t-1c3j).
func TestAVerdictThatIsNotFinalNamesTheUnfinishedJobs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		timeout    time.Duration
		conclusion string
	}{
		{"pending", time.Hour, "pending"},
		{"timed_out", 30 * time.Second, "timed_out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{
				polls: [][]RunState{{completed(1, "lint", "success"), queued(2, "build"), running(3, "ci")}},
				jobs: map[int64][]JobState{
					2: {job(21, "test (macos)", "queued")},
					3: {job(31, "vet", "completed"), job(32, "test", "in_progress"), job(33, "deploy", "waiting")},
				},
			}
			o := opts()
			o.MaxBlock, o.Timeout = 30*time.Second, tc.timeout
			v, err := Run(context.Background(), p, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion || ExitCode(v) != core.CodeNotConcluded {
				t.Fatalf("got %s (exit %d), want %s (exit 124)", v.Conclusion, ExitCode(v), tc.conclusion)
			}
			if v.Runs[0].UnfinishedJobs != nil {
				t.Errorf("a finished run has unfinished jobs: %+v", v.Runs[0].UnfinishedJobs)
			}
			build := []model.UnfinishedJob{{ID: 21, Name: "test (macos)", Status: "queued", HTMLURL: "job"}}
			if !slices.Equal(v.Runs[1].UnfinishedJobs, build) {
				t.Errorf("build: unfinished jobs = %+v, want %+v", v.Runs[1].UnfinishedJobs, build)
			}
			ci := []model.UnfinishedJob{{ID: 32, Name: "test", Status: "in_progress", HTMLURL: "job"},
				{ID: 33, Name: "deploy", Status: "waiting", HTMLURL: "job"}}
			if !slices.Equal(v.Runs[2].UnfinishedJobs, ci) {
				t.Errorf("ci: unfinished jobs = %+v, want %+v", v.Runs[2].UnfinishedJobs, ci)
			}
			// Once, right before the verdict, and not at each of the 4 polls.
			if want := [][]int64{{2, 3}}; !slices.EqualFunc(p.jobsAsked, want, slices.Equal[[]int64]) {
				t.Errorf("asked for the jobs of %v, want %v", p.jobsAsked, want)
			}
			if v.Note != needsNote {
				t.Errorf("note = %q, want %q", v.Note, needsNote)
			}
		})
	}
}

// GitHub lists a job that waits for another through `needs` only after that one has
// finished, so a run that is going can have no unfinished job listed. The verdict
// tells that from a run GitHub did not answer for.
func TestARunWithNoUnfinishedJobListedHasAnEmptyList(t *testing.T) {
	p := &fakePoller{
		polls: [][]RunState{{running(1, "ci")}},
		jobs:  map[int64][]JobState{1: {job(11, "build", "completed")}},
	}
	o := opts()
	o.MaxBlock = 30 * time.Second
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Runs[0].UnfinishedJobs; got == nil || len(got) != 0 {
		t.Errorf("unfinished jobs = %#v, want an empty list that is not nil", got)
	}
	if v.Note != needsNote {
		t.Errorf("note = %q, want %q", v.Note, needsNote)
	}
}

// The jobs are an extra: a verdict that lacks them is the verdict wait gave before it
// asked for them.
func TestAVerdictStandsWithoutTheJobs(t *testing.T) {
	denied := core.APIf("GitHub denied GET /jobs (403): {\n\"message\": \"no\"}")
	for _, tc := range []struct {
		name  string
		errAt int64
		build bool // whether the run asked about first has its jobs
		note  string
	}{
		{"GitHub answers for no run", 2, false,
			`the jobs of 2 unfinished run(s) are not listed: GitHub denied GET /jobs (403): { "message": "no"}`},
		{"GitHub answers for the first run only", 3, true,
			needsNote + `; the jobs of 1 unfinished run(s) are not listed: GitHub denied GET /jobs (403): { "message": "no"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePoller{
				polls:   [][]RunState{{queued(2, "build"), running(3, "ci")}},
				jobs:    map[int64][]JobState{2: {job(21, "test", "queued")}},
				jobsErr: denied, jobsErrAt: tc.errAt,
			}
			o := opts()
			o.MaxBlock = 30 * time.Second
			v, err := Run(context.Background(), p, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != "pending" || ExitCode(v) != core.CodeNotConcluded || len(v.Runs) != 2 {
				t.Fatalf("got %+v (exit %d), want pending (exit 124) with both runs", v, ExitCode(v))
			}
			if got := len(v.Runs[0].UnfinishedJobs) == 1; got != tc.build {
				t.Errorf("build: unfinished jobs = %+v", v.Runs[0].UnfinishedJobs)
			}
			if v.Runs[1].UnfinishedJobs != nil {
				t.Errorf("ci: unfinished jobs = %+v, want none: GitHub did not answer for it", v.Runs[1].UnfinishedJobs)
			}
			if v.Note != tc.note {
				t.Errorf("note = %q, want %q", v.Note, tc.note)
			}
		})
	}
}

// Each case is a verdict with nothing to ask the jobs of, or no one to ask.
func TestTheJobsAreNotAskedFor(t *testing.T) {
	limit := &core.RateLimitError{Err: core.APIf("rate limit"), ResetAt: epoch.Add(time.Hour)}
	for _, tc := range []struct {
		name       string
		runs       [][]RunState
		suites     []Suite
		script     []error
		conclusion string
	}{
		{"when the runs finish", [][]RunState{{running(1, "ci")}, {completed(1, "ci", "success")}}, nil, []error{nil}, "success"},
		{"of a run known only through its check suite", [][]RunState{{inSuite(completed(1, "lint", "success"), 10)}},
			[]Suite{suite(10, "completed", "success"), suite(20, "queued", "")}, []error{nil}, "pending"},
		{"after a poll that failed", [][]RunState{{running(1, "ci")}}, nil, []error{nil, errBadGateway}, "pending"},
		{"under a rate limit", [][]RunState{{running(1, "ci")}}, nil, []error{nil, limit}, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &scriptedPoller{fakePoller: &fakePoller{polls: tc.runs, suites: [][]Suite{tc.suites}}, script: tc.script}
			o := opts()
			o.MaxBlock = 15 * time.Second
			v, err := Run(context.Background(), p, newClock(), o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion {
				t.Fatalf("conclusion = %q, want %q", v.Conclusion, tc.conclusion)
			}
			if len(p.jobsAsked) != 0 || strings.Contains(v.Note, "jobs") {
				t.Errorf("asked for the jobs of %v, note = %q: want no question and no word about jobs", p.jobsAsked, v.Note)
			}
		})
	}
}

type interruptedJobs struct {
	*fakePoller
	cancel context.CancelFunc
}

func (p *interruptedJobs) Jobs(ctx context.Context, _ []int64) (map[int64][]JobState, error) {
	p.cancel()
	return nil, core.APIf("GET /jobs: %v", ctx.Err())
}

// The request for the jobs fails on a Ctrl-C like on anything else, and a pending
// verdict with exit 124 would hide the Ctrl-C.
func TestCancelledDuringJobsReturnsCtxErr(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &interruptedJobs{fakePoller: &fakePoller{polls: [][]RunState{{running(1, "ci")}}}, cancel: cancel}
	o := opts()
	o.MaxBlock = 30 * time.Second
	if _, err := Run(ctx, p, newClock(), o); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}
