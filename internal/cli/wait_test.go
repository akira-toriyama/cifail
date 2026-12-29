package cli

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/wait"
	"github.com/spf13/cobra"
)

func TestFinishSilentSkipsStderr(t *testing.T) {
	var buf bytes.Buffer
	old := errOut
	errOut = &buf
	defer func() { errOut = old }()

	code := finish(&core.Error{Code: core.CodeNotConcluded, Silent: true, Msg: "x"})
	if code != 124 {
		t.Errorf("code = %d, want 124", code)
	}
	if buf.Len() != 0 {
		t.Errorf("silent error must not write stderr, got %q", buf.String())
	}
}

func TestFinishNonSilentWritesEnvelope(t *testing.T) {
	var buf bytes.Buffer
	old := errOut
	errOut = &buf
	defer func() { errOut = old }()

	code := finish(&core.Error{Code: core.CodeAPI, Msg: "boom"})
	if code != 3 {
		t.Errorf("code = %d, want 3", code)
	}
	if !strings.Contains(buf.String(), "boom") {
		t.Errorf("want error envelope, got %q", buf.String())
	}
}

func TestRunWaitRejectsBadFlags(t *testing.T) {
	withWaitFlags(t)
	cases := []struct {
		name                        string
		budget, ctx                 int
		timeout, maxBlock, interval time.Duration
	}{
		{"budget", 0, 0, time.Minute, time.Minute, time.Second},
		{"context", 8192, -1, time.Minute, time.Minute, time.Second},
		{"timeout", 8192, 0, 0, time.Minute, time.Second},
		{"max-block", 8192, 0, time.Minute, 0, time.Second},
		{"interval", 8192, 0, time.Minute, time.Minute, -time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waitBudget, waitContext, waitTimeout, waitMaxBlock, waitInterval = tc.budget, tc.ctx, tc.timeout, tc.maxBlock, tc.interval
			err := runWait(nil, nil)
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
				t.Fatalf("want usage error, got %v", err)
			}
		})
	}
}

// A call shorter than the startup grace never prints no_runs: two calls with
// `--max-block 15s` both printed `pending · 0 runs` for a commit of cifail that has no
// run (9e2b56a, 2026-12-24). So the flag takes no less, and the error names the least.
func TestMaxBlockUnderTheStartupGraceIsRefused(t *testing.T) {
	withWaitFlags(t)
	waitMaxBlock = wait.DefaultStartupGrace - time.Second
	err := runWait(nil, nil)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUsage || !strings.Contains(ce.Msg, "--max-block must be at least 1m0s, got 59s") {
		t.Fatalf("want a usage error that names the least value, got %v", err)
	}
}

func TestRunWaitRejectsTwoTargets(t *testing.T) {
	cases := []struct {
		name string
		run  int64
		pr   int
		sha  string
	}{
		{"run and pr", 1, 2, ""},
		{"run and sha", 1, 0, "main"},
		{"pr and sha", 0, 2, "main"},
		{"negative run", -1, 0, ""},
		{"negative pr", 0, -1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withWaitFlags(t)
			waitRun, waitPR, waitSHA = tc.run, tc.pr, tc.sha
			err := runWait(nil, nil)
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
				t.Fatalf("want usage error, got %v", err)
			}
		})
	}
}

// A bare number is how a caller guesses "wait on PR 42": the error must name
// the flags, which cobra's own "unknown command" does not.
func TestWaitArgsNamesTheTargetFlags(t *testing.T) {
	if err := waitArgs(nil, nil); err != nil {
		t.Fatalf("no args: %v", err)
	}
	err := waitArgs(nil, []string{"42"})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
		t.Fatalf("want usage error, got %v", err)
	}
	for _, want := range []string{`"42"`, "--pr", "--run", "--sha"} {
		if !strings.Contains(ce.Msg, want) {
			t.Errorf("message %q does not mention %s", ce.Msg, want)
		}
	}
}

type fakeWaitResolver struct {
	calls []string
}

func (f *fakeWaitResolver) Run(_ context.Context, id int64) (gh.RunSummary, error) {
	f.calls = append(f.calls, fmt.Sprintf("run %d", id))
	return gh.RunSummary{ID: id, HeadSHA: "runhead"}, nil
}

func (f *fakeWaitResolver) PullHeadSHA(_ context.Context, pr int) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("pr %d", pr))
	return "prhead", nil
}

func (f *fakeWaitResolver) ResolveCommit(_ context.Context, ref string) (string, error) {
	f.calls = append(f.calls, "commit "+ref)
	return "resolved", nil
}

func TestResolveWaitSHA(t *testing.T) {
	const lower = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	cases := []struct {
		name     string
		run      int64
		pr       int
		sha      string
		want     string
		wantCall string // "" = no API call
	}{
		{"run reports the run's head", 7, 0, "", "runhead", "run 7"},
		{"pr reports the pull request's head", 0, 42, "", "prhead", "pr 42"},
		{"full sha needs no API call", 0, 0, strings.ToUpper(lower), lower, ""},
		{"short sha goes through the commits API", 0, 0, "1c27b08", "resolved", "commit 1c27b08"},
		{"branch goes through the commits API", 0, 0, "wo/topic", "resolved", "commit wo/topic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withWaitFlags(t)
			waitRun, waitPR, waitSHA = tc.run, tc.pr, tc.sha
			f := &fakeWaitResolver{}
			got, err := resolveWaitSHA(context.Background(), f, t.TempDir())
			if err != nil {
				t.Fatalf("resolveWaitSHA: %v", err)
			}
			if got != tc.want {
				t.Errorf("sha = %q, want %q", got, tc.want)
			}
			if call := strings.Join(f.calls, ","); call != tc.wantCall {
				t.Errorf("API calls = %q, want %q", call, tc.wantCall)
			}
		})
	}
}

// gh spells the repository flag -R, and prq's handoff line is `cifail --run <id>
// -R <repo>`: every command that takes --repo takes -R.
func TestRepoFlagHasShorthandR(t *testing.T) {
	root := newRootCmd()
	cmds := map[string]*cobra.Command{"cifail": root}
	for _, name := range []string{"wait", "flake", "delta"} {
		c, _, err := root.Find([]string{name})
		if err != nil {
			t.Fatalf("find %s: %v", name, err)
		}
		cmds[name] = c
	}
	for name, c := range cmds {
		f := c.Flags().ShorthandLookup("R")
		if f == nil || f.Name != "repo" {
			t.Errorf("%s: -R is not the shorthand of --repo", name)
		}
	}
}

func TestNormalizeSHA(t *testing.T) {
	const lower = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	upper := strings.ToUpper(lower)
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{"lowercase passthrough", lower, lower, true},
		{"uppercase canonicalized", upper, lower, true},
		{"mixed case canonicalized", "1C27b08E9d3a4f5061728394a5b6c7d8e9f00112", lower, true},
		{"short rejected", "1c27b08", "", false},
		{"too long rejected", lower + "a", "", false},
		{"non-hex rejected", "z" + lower[1:], "", false},
		{"empty rejected", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeSHA(tc.in)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("normalizeSHA(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestInterruptOr(t *testing.T) {
	boom := core.APIf("boom")
	if got := interruptOr(context.Background(), boom); !errors.Is(got, boom) {
		t.Errorf("live ctx: got %v, want the original error", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := interruptOr(ctx, boom)
	var ce *core.Error
	if !errors.As(got, &ce) || ce.Code != core.CodeInterrupted || !ce.Silent {
		t.Errorf("cancelled ctx: got %v, want a silent CodeInterrupted", got)
	}
}

func TestRealClockSleepCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (realClock{}).Sleep(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("Sleep on cancelled ctx = %v, want context.Canceled", err)
	}
}

// fakeGitHub answers the requests a command makes about o/r, by the path after
// /repos/o/r and the head_sha asked for, with the scripted answers in order. The last
// one repeats.
type fakeGitHub struct {
	answers map[string][]answer
	calls   map[string]int
	// with names, for a path, the path whose requests its script goes by: its answer i
	// is what it holds at request i for that other path. So the jobs of a run change with
	// the run, however often the command asks for them.
	with map[string]string
	// hang names the paths that get no answer: a request for one ends when its context
	// does.
	hang map[string]bool
}

type answer struct {
	status int
	body   string
}

func (f *fakeGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
	if sha := r.URL.Query().Get("head_sha"); sha != "" {
		path += "?head_sha=" + sha
	}
	if f.hang[path] {
		f.calls[path]++
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	w := httptest.NewRecorder()
	if script := f.answers[path]; len(script) > 0 {
		n := f.calls[path]
		if lead, ok := f.with[path]; ok {
			n = max(f.calls[lead]-1, 0)
		}
		a := script[min(n, len(script)-1)]
		w.WriteHeader(a.status)
		_, _ = w.WriteString(a.body)
	} else {
		w.WriteHeader(http.StatusNotFound)
	}
	f.calls[path]++
	return w.Result(), nil
}

const (
	runPath  = "/actions/runs/7"
	jobsPath = "/actions/runs/7/jobs"
	logsPath = "/actions/runs/7/logs"
)

func runIs(status, conclusion string) answer {
	return answer{200, fmt.Sprintf(`{"id":7,"name":"ci","status":%q,"conclusion":%q,"head_sha":"1c27b08e9d"}`, status, conclusion)}
}

func waitOnRun7(t *testing.T, f *fakeGitHub) (stdout string, err error) {
	t.Helper()
	return runCifail(t, f, "wait", "-R", "o/r", "--run", "7", "--interval", "1ms")
}

// runCifail runs a whole command against f: only the network and the `gh` that hands
// out the token are replaced.
func runCifail(t *testing.T, f *fakeGitHub, args ...string) (stdout string, err error) {
	t.Helper()
	return runCifailContext(context.Background(), t, f, args...)
}

func runCifailContext(ctx context.Context, t *testing.T, f *fakeGitHub, args ...string) (stdout string, err error) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho token\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	f.calls = map[string]int{}
	var buf bytes.Buffer
	oldOut, oldTransport := out, http.DefaultTransport
	out, http.DefaultTransport = &buf, f
	t.Cleanup(func() { out, http.DefaultTransport = oldOut, oldTransport })

	// newRootCmd sets every flag variable to its default, for this test and for the next.
	cmd := newRootCmd()
	t.Cleanup(func() { newRootCmd() })
	cmd.SetArgs(args)
	err = cmd.ExecuteContext(ctx)
	return buf.String(), err
}

func redRun7(logs ...answer) *fakeGitHub {
	return &fakeGitHub{answers: map[string][]answer{
		runPath: {runIs("completed", "failure")},
		runPath + "/jobs": {{200, `{"total_count":1,"jobs":[{"id":9,"name":"build","conclusion":"failure",
			"steps":[{"number":5,"name":"go test","conclusion":"failure"}]}]}`}},
		"/check-runs/9/annotations": {{200, `[{"annotation_level":"failure","message":"exit code 1"}]`}},
		logsPath:                    logs,
	}}
}

// The run is known to be red before its log is asked for. An expired log made wait
// exit 3 with nothing on stdout (furrow run 31606825590, 2026-12-23).
func TestWaitReportsARedRunWithoutItsLog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		logs  answer
		asked int
		why   string
	}{
		{"the log is gone", answer{410, `{"message":"Server Error"}`}, 1,
			"GitHub no longer has the logs of run 7 (410 Gone)"},
		{"no access to the log", answer{403, "{\n\"message\": \"Must have admin rights\"}"}, 1,
			`GitHub denied GET /repos/o/r/actions/runs/7/logs (403) — token may lack access to o/r: { "message": "Must have admin rights"}`},
		{"the log download keeps failing", answer{502, "<html>\n</html>"}, 6,
			"GitHub GET /repos/o/r/actions/runs/7/logs failed (502 Bad Gateway)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := redRun7(tc.logs)
			stdout, err := waitOnRun7(t, f)
			if code := core.ExitCode(err); code != 1 {
				t.Errorf("exit = %d (%v), want 1", code, err)
			}
			_, blocks, _ := strings.Cut(stdout, "\n")
			want := "failure: ci\n" +
				"  job \"build\" step 5 \"go test\"\n" +
				"    failure: exit code 1\n" +
				"note: ci: no log excerpts: " + tc.why + "\n"
			if !strings.HasPrefix(stdout, "failure · 1 run · ") || blocks != want {
				t.Errorf("stdout:\n%s\nwant a failure of 1 run, then:\n%s", stdout, want)
			}
			if got := f.calls[logsPath]; got != tc.asked {
				t.Errorf("asked for the log %d times, want %d", got, tc.asked)
			}
		})
	}
}

func jobsAre(jobs ...string) answer {
	return answer{200, fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(jobs, ","))}
}

func logArchiveOf(t *testing.T, files map[string]string) answer {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, log := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(log)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return answer{200, buf.String()}
}

// A run can be started again between the poll that shows it red and the request for
// its log. wait answered for the run that was going again as if it were the red one:
// with no failed job in the new attempt it exited 1 on an error, without a verdict, and
// with one it printed a failure while the run went on. It did both on real runs too
// (glyph-livefire#273, 2026-12-24).
func TestWaitGoesOnWhenARedRunIsStartedAgain(t *testing.T) {
	// moment is run 7 at one request for it, with the jobs it has then.
	type moment struct{ run, jobs answer }
	job := func(id int, name, status, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"conclusion":%q}`, id, name, status, conclusion)
	}
	red := moment{runIs("completed", "failure"), jobsAre(job(8, "lint", "completed", "failure"))}
	for _, tc := range []struct {
		name string
		// again is the run from the request that finds it started again, the one before
		// its log. Two polls follow, and for a red run one more request before the log
		// and one after it.
		again     []moment
		exit      int
		want      string
		jobsAsked int
	}{
		{"no job of the new attempt has failed yet, and it passes",
			[]moment{
				{runIs("queued", ""), jobsAre(job(10, "lint", "queued", ""))},
				{runIs("in_progress", ""), jobsAre(job(10, "lint", "in_progress", ""))},
				{runIs("completed", "success"), jobsAre(job(10, "lint", "completed", "success"))},
			},
			0,
			"success · 1 run · 0s · 1c27b08\n" +
				"success: ci\n",
			0},
		{"a job of the new attempt has failed already, and another fails later",
			[]moment{
				{runIs("in_progress", ""), jobsAre(job(10, "lint", "completed", "failure"), job(11, "build", "in_progress", ""))},
				{runIs("in_progress", ""), jobsAre(job(10, "lint", "completed", "failure"), job(11, "build", "in_progress", ""))},
				{runIs("completed", "failure"), jobsAre(job(10, "lint", "completed", "failure"), job(11, "build", "completed", "failure"))},
			},
			1,
			"failure · 1 run · 0s · 1c27b08\n" +
				"failure: ci\n" +
				"  job \"lint\" step 0 \"(job log)\"\n" +
				"    log line 1 (full):\n" +
				"      ##[error]lint, attempt 2\n" +
				"  job \"build\" step 0 \"(job log)\"\n" +
				"    log line 1 (full):\n" +
				"      ##[error]build, attempt 2\n",
			1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeGitHub{
				answers: map[string][]answer{
					// The archive is that of the attempt that has finished. Of one that has
					// not, GitHub has none and gives the log of a job by the id of the job.
					logsPath:                {logArchiveOf(t, map[string]string{"0_lint.txt": "##[error]lint, attempt 2", "1_build.txt": "##[error]build, attempt 2"})},
					"/actions/jobs/10/logs": {{200, "##[error]lint, attempt 2"}},
				},
				with: map[string]string{jobsPath: runPath},
			}
			// The first request resolves the target, and the second is the poll that ends
			// the wait.
			for _, m := range append([]moment{red, red}, tc.again...) {
				f.answers[runPath] = append(f.answers[runPath], m.run)
				f.answers[jobsPath] = append(f.answers[jobsPath], m.jobs)
			}
			stdout, err := waitOnRun7(t, f)
			if code := core.ExitCode(err); code != tc.exit || stdout != tc.want {
				t.Errorf("exit = %d (%v), want %d; stdout:\n%s\nwant:\n%s", code, err, tc.exit, stdout, tc.want)
			}
			if got := f.calls[jobsPath]; got != tc.jobsAsked {
				t.Errorf("asked for the jobs %d times, want %d: an attempt that has not finished has none to report", got, tc.jobsAsked)
			}
		})
	}
}

func run7(attempt int, status, conclusion string) answer {
	return answer{200, fmt.Sprintf(`{"id":7,"name":"ci","status":%q,"conclusion":%q,"run_attempt":%d,"head_sha":"1c27b08e9d"}`,
		status, conclusion, attempt)}
}

func failedJob(id int, name string) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"status":"completed","conclusion":"failure"}`, id, name)
}

// A run can also be started again after the request that shows wait the run by its id,
// while wait reads the jobs and the log. wait then printed a failure for a run that was
// going again (found in the review of cifail#100, 2026-12-24). So wait asks about the run
// once more after the log. The answers here are those GitHub gave within a second of a
// rerun on glyph-livefire#274 (2026-12-24): no job at all, and the log archive of the
// attempt before.
func TestWaitGoesOnWhenARedRunIsStartedAgainWhileItIsRead(t *testing.T) {
	// request is one request for run 7 by its id, with the jobs the run has then.
	type request struct{ run, jobs answer }
	old := jobsAre(failedJob(8, "lint"))
	red := request{run7(1, "completed", "failure"), old}
	archive := func(job string, attempt int) answer {
		return logArchiveOf(t, map[string]string{"0_" + job + ".txt": fmt.Sprintf("##[error]%s, attempt %d", job, attempt)})
	}
	for _, tc := range []struct {
		name string
		// asked is every request for the run after the two that come first: the one that
		// resolves the target and the poll that shows the run red.
		asked []request
		logs  []answer
		exit  int
		want  string
	}{
		{"before its jobs are read, and the new attempt passes",
			[]request{
				{run7(1, "completed", "failure"), jobsAre()},
				// Asked once more. GitHub still gives the number of the attempt before.
				{run7(1, "queued", ""), old},
				{run7(2, "in_progress", ""), old},
				{run7(2, "completed", "success"), old},
			},
			nil,
			0,
			"success · 1 run · 0s · 1c27b08\n" +
				"success: ci\n"},
		{"before its log is read, and the new attempt fails",
			[]request{
				red,
				{run7(1, "queued", ""), old},
				{run7(2, "in_progress", ""), old},
				{run7(2, "completed", "failure"), old},
				{run7(2, "completed", "failure"), jobsAre(failedJob(10, "lint"))},
				{run7(2, "completed", "failure"), old},
			},
			[]answer{archive("lint", 1), archive("lint", 2)},
			1,
			"failure · 1 run · 0s · 1c27b08\n" +
				"failure: ci\n" +
				"  job \"lint\" step 0 \"(job log)\"\n" +
				"    log line 1 (full):\n" +
				"      ##[error]lint, attempt 2\n"},
		// Not measured: no run on GitHub was seen to finish an attempt this fast.
		{"and has failed again, in another job, by the time wait asks once more",
			[]request{
				red,
				{run7(2, "completed", "failure"), old},
				{run7(2, "completed", "failure"), old},
				{run7(2, "completed", "failure"), jobsAre(failedJob(11, "build"))},
				{run7(2, "completed", "failure"), old},
			},
			// The archive is that of the new attempt already, and has no log of lint.
			[]answer{archive("build", 2)},
			1,
			"failure · 1 run · 0s · 1c27b08\n" +
				"failure: ci\n" +
				"  job \"build\" step 0 \"(job log)\"\n" +
				"    log line 1 (full):\n" +
				"      ##[error]build, attempt 2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeGitHub{
				answers: map[string][]answer{logsPath: tc.logs},
				with:    map[string]string{jobsPath: runPath},
			}
			for _, r := range append([]request{red, red}, tc.asked...) {
				f.answers[runPath] = append(f.answers[runPath], r.run)
				f.answers[jobsPath] = append(f.answers[jobsPath], r.jobs)
			}
			stdout, err := waitOnRun7(t, f)
			if code := core.ExitCode(err); code != tc.exit || stdout != tc.want {
				t.Errorf("exit = %d (%v), want %d; stdout:\n%s\nwant:\n%s", code, err, tc.exit, stdout, tc.want)
			}
			if got, want := f.calls[runPath], 2+len(tc.asked); got != want {
				t.Errorf("asked for the run %d times, want %d", got, want)
			}
		})
	}
}

// A commit with two red runs. wait reads the log of one after the log of the other, so a
// run can be started again when its own log is read already. wait asks about each run
// once more only after the last log.
func TestWaitGoesOnWhenARedRunIsStartedAgainWhileAnotherIsRead(t *testing.T) {
	const sha = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	// The list has the newer run first, as GitHub's has.
	list := func(lint string) answer {
		return answer{200, fmt.Sprintf(`{"total_count":2,"workflow_runs":[
			{"id":8,"workflow_id":6,"name":"lint",%s},
			{"id":7,"workflow_id":5,"name":"ci","status":"completed","conclusion":"failure"}]}`, lint)}
	}
	const lintPath = "/actions/runs/8"
	f := &fakeGitHub{answers: map[string][]answer{
		"/actions/runs?head_sha=" + sha: {
			list(`"status":"completed","conclusion":"failure"`),
			list(`"status":"in_progress","conclusion":""`),
			list(`"status":"completed","conclusion":"success"`),
		},
		"/commits/" + sha + "/check-suites": {{200, `{"total_count":0,"check_suites":[]}`}},
		// Run 8 is read first. It is still red before its jobs are read, and queued when
		// wait asks once more, after the log of run 7.
		lintPath: {
			{200, `{"id":8,"name":"lint","status":"completed","conclusion":"failure","run_attempt":1}`},
			{200, `{"id":8,"name":"lint","status":"queued","conclusion":"","run_attempt":1}`},
		},
		lintPath + "/jobs": {jobsAre(failedJob(80, "vet"))},
		lintPath + "/logs": {logArchiveOf(t, map[string]string{"0_vet.txt": "##[error]vet"})},
		runPath:            {run7(1, "completed", "failure")},
		jobsPath:           {jobsAre(failedJob(70, "build"))},
		logsPath:           {logArchiveOf(t, map[string]string{"0_build.txt": "##[error]build"})},
	}}
	stdout, err := runCifail(t, f, "wait", "-R", "o/r", "--sha", sha, "--interval", "1ms")
	want := "failure · 2 runs · 0s · 1c27b08\n" +
		"failure: ci\n" +
		"  job \"build\" step 0 \"(job log)\"\n" +
		"    log line 1 (full):\n" +
		"      ##[error]build\n" +
		"success: lint\n"
	if code := core.ExitCode(err); code != 1 || stdout != want {
		t.Errorf("exit = %d (%v), want 1; stdout:\n%s\nwant:\n%s", code, err, stdout, want)
	}
	if got := f.calls[lintPath]; got != 2 {
		t.Errorf("asked for run 8 by its id %d times, want 2: before its jobs, and after the log of run 7", got)
	}
	// The log of run 7 is read again at the poll that ends the wait: run 7 can be
	// started again too.
	if got := f.calls[logsPath]; got != 2 {
		t.Errorf("asked for the log of run 7 %d times, want 2", got)
	}
}

// The run list of a commit can show the attempt that failed when the run, asked by its
// id, has finished green in a newer one. wait exited 1 on the error that the run did not
// fail, with no verdict. It now leaves the run to the next poll. That the list falls this
// far behind is read off the code, and not measured on GitHub.
func TestWaitLeavesARunThatFinishedAgainToTheNextPoll(t *testing.T) {
	const sha = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	list := func(conclusion string) answer {
		return answer{200, fmt.Sprintf(`{"total_count":1,"workflow_runs":[
			{"id":7,"workflow_id":5,"name":"ci","status":"completed","conclusion":%q}]}`, conclusion)}
	}
	f := &fakeGitHub{answers: map[string][]answer{
		"/actions/runs?head_sha=" + sha:     {list("failure"), list("success")},
		"/commits/" + sha + "/check-suites": {{200, `{"total_count":0,"check_suites":[]}`}},
		runPath:                             {run7(2, "completed", "success")},
	}}
	stdout, err := runCifail(t, f, "wait", "-R", "o/r", "--sha", sha, "--interval", "1ms")
	want := "success · 1 run · 0s · 1c27b08\n" +
		"success: ci\n"
	if err != nil || stdout != want {
		t.Errorf("err = %v; stdout:\n%s\nwant:\n%s", err, stdout, want)
	}
}

// One failed request used to end the wait with exit 3, whatever CI did next.
func TestWaitOutlastsAFailedPoll(t *testing.T) {
	bad := answer{502, "<html></html>"}
	f := &fakeGitHub{answers: map[string][]answer{
		// The first answer resolves the target; the other three are the polls.
		runPath: {runIs("in_progress", ""), runIs("in_progress", ""), bad, runIs("completed", "success")},
	}}
	stdout, err := waitOnRun7(t, f)
	if err != nil {
		t.Fatalf("err = %v, want none", err)
	}
	if !strings.HasPrefix(stdout, "success · 1 run · ") {
		t.Errorf("stdout = %q, want a success", stdout)
	}
}

func TestWaitGivesUpOnTheAPI(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		asked  int
	}{
		{"a 502 that stays ends the wait after the limit", 502, 6},
		{"a 404 ends it at once", 404, 1},
		{"a 401 ends it at once", 401, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeGitHub{answers: map[string][]answer{runPath: {{tc.status, "{}"}}}}
			stdout, err := waitOnRun7(t, f)
			if code := core.ExitCode(err); code != int(core.CodeAPI) || stdout != "" {
				t.Errorf("exit = %d, stdout = %q, want 3 and nothing", code, stdout)
			}
			if got := f.calls[runPath]; got != tc.asked {
				t.Errorf("asked %d times, want %d", got, tc.asked)
			}
		})
	}
}

// The whole command on a run that does not finish: --max-block ends the call. Without
// the flag the call lasts 9 minutes, and the context ends a call that waits that long,
// with exit 130.
func TestMaxBlockEndsTheCall(t *testing.T) {
	if got, want := newWaitCmd().Flags().Lookup("max-block").DefValue, wait.DefaultMaxBlock.String(); got != want {
		t.Errorf("the default of --max-block is %s, want %s", got, want)
	}
	withStartupGrace(t, 0)
	f := &fakeGitHub{answers: map[string][]answer{runPath: {runIs("in_progress", "")}}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stdout, err := runCifailContext(ctx, t, f, "wait", "-R", "o/r", "--run", "7", "--interval", "1ms", "--max-block", "20ms")
	if code := core.ExitCode(err); code != int(core.CodeNotConcluded) || !strings.HasPrefix(stdout, "pending · 1 run · ") {
		t.Errorf("exit = %d (%v), stdout = %q, want 124 and a pending verdict", code, err, stdout)
	}
}

// The whole command on a run that does not finish, with the jobs GitHub lists for it
// when the call ends.
func TestWaitThatEndsPendingNamesTheUnfinishedJobs(t *testing.T) {
	const needs = "more jobs can be left than the unfinished ones named here: " +
		"GitHub lists a job that waits for another through `needs` only after that one has finished"
	listed := jobsAre(`{"id":10,"name":"vet","status":"completed","conclusion":"success"}`,
		`{"id":11,"name":"test (macos)","status":"queued","conclusion":null}`)
	for _, tc := range []struct {
		name string
		jobs answer
		hang bool
		args []string
		want string
	}{
		{"as text", listed, false, nil,
			"pending · 1 run · 0s · 1c27b08\n" +
				"in_progress: ci\n" +
				"  job \"test (macos)\" queued\n" +
				"note: " + needs + "\n" +
				"next: not finished within this call; run the same command again to keep waiting\n"},
		{"as JSON", listed, false, []string{"--ndjson"},
			`{"sha":"1c27b08e9d","status":"in_progress","conclusion":"pending","elapsed_s":0,` +
				`"runs":[{"id":7,"name":"ci","status":"in_progress","conclusion":"",` +
				`"unfinished_jobs":[{"id":11,"name":"test (macos)","status":"queued"}]}],` +
				`"budget":{"limit_bytes":0,"used_bytes":0,"omitted_lines":0},"note":"` + needs + `"}` + "\n"},
		{"and stands when GitHub fails to list them", answer{502, "<html></html>"}, false, nil,
			"pending · 1 run · 0s · 1c27b08\n" +
				"in_progress: ci\n" +
				"note: the jobs of 1 unfinished run(s) are not listed: " +
				"GitHub GET /repos/o/r/actions/runs/7/jobs?per_page=100&page=1 failed (502 Bad Gateway)\n" +
				"next: not finished within this call; run the same command again to keep waiting\n"},
		{"and stands when GitHub does not answer in time", answer{}, true, nil,
			"pending · 1 run · 0s · 1c27b08\n" +
				"in_progress: ci\n" +
				"note: the jobs of 1 unfinished run(s) are not listed: GitHub took longer than 5ms to list them\n" +
				"next: not finished within this call; run the same command again to keep waiting\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := jobsTimeout
			jobsTimeout = 5 * time.Millisecond
			t.Cleanup(func() { jobsTimeout = old })
			withStartupGrace(t, 0)
			f := &fakeGitHub{
				answers: map[string][]answer{runPath: {runIs("in_progress", "")}, jobsPath: {tc.jobs}},
				hang:    map[string]bool{jobsPath: tc.hang},
			}
			args := append([]string{"wait", "-R", "o/r", "--run", "7", "--interval", "1ms", "--max-block", "20ms"}, tc.args...)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			stdout, err := runCifailContext(ctx, t, f, args...)
			if code := core.ExitCode(err); code != int(core.CodeNotConcluded) || stdout != tc.want {
				t.Errorf("exit = %d (%v), want 124; stdout:\n%s\nwant:\n%s", code, err, stdout, tc.want)
			}
			if got := f.calls[jobsPath]; got != 1 {
				t.Errorf("asked for the jobs %d times, want 1", got)
			}
		})
	}
}

// Callers took --timeout for the length of the call: 38 of 158 calls with --timeout 10m or
// less ended within 30 seconds, and some were run again as they were (2026-12-24 to 27,
// counted for projects task t-s7z8). The command that the last line gives has to wait.
func TestTheTimeoutThatATimedOutWaitGivesWaits(t *testing.T) {
	const runs = `{"id":7,"name":"ci","status":"in_progress","conclusion":"","head_sha":"1c27b08e9d","run_started_at":%q}`
	for _, tc := range []struct {
		name    string
		age     time.Duration
		timeout []string
	}{
		{"the run is older than the --timeout given", 12 * time.Minute, []string{"--timeout", "9m"}},
		{"the run is older than the default --timeout", 26 * time.Hour, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withStartupGrace(t, 0)
			started := time.Now().Add(-tc.age).UTC().Format(time.RFC3339)
			f := &fakeGitHub{answers: map[string][]answer{
				runPath: {{200, fmt.Sprintf(runs, started)}}, jobsPath: {jobsAre()},
			}}
			args := []string{"wait", "-R", "o/r", "--run", "7", "--interval", "1ms", "--max-block", "20ms"}
			stdout, err := runCifail(t, f, append(args, tc.timeout...)...)
			given := regexp.MustCompile(`run the same command with (--timeout) (\S+) `).FindStringSubmatch(stdout)
			if core.ExitCode(err) != int(core.CodeNotConcluded) || !strings.HasPrefix(stdout, "timed_out · ") || given == nil {
				t.Fatalf("err = %v, stdout = %q, want timed_out and the --timeout to give", err, stdout)
			}
			stdout, err = runCifail(t, f, append(args, given[1:]...)...)
			if core.ExitCode(err) != int(core.CodeNotConcluded) || !strings.HasPrefix(stdout, "pending · ") {
				t.Errorf("with %v: err = %v, stdout = %q, want pending: the call waits its --max-block", given[1:], err, stdout)
			}
		})
	}
}

// Right after a push, `wait --pr` printed the red verdict of the commit before it
// (dotfiles#530, 2026-12-23).
func TestPRFollowsAPushTheAPIHasNotSeen(t *testing.T) {
	const before, pushed = "1111111aaaa", "2222222bbbb"
	runOf := func(id int, conclusion, sha string) string {
		return fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":%d,"name":"ci","status":"completed","conclusion":%q,"head_sha":%q}]}`,
			id, conclusion, sha)
	}
	f := &fakeGitHub{answers: map[string][]answer{
		"/pulls/9":                             {{200, `{"state":"open","head":{"sha":"` + before + `","ref":"wo/x","repo":{"full_name":"o/r"}}}`}},
		"/git/ref/heads/wo/x":                  {{200, `{"object":{"sha":"` + pushed + `"}}`}},
		"/actions/runs?head_sha=" + before:     {{200, runOf(7, "failure", before)}},
		"/actions/runs?head_sha=" + pushed:     {{200, runOf(8, "success", pushed)}},
		"/commits/" + pushed + "/check-suites": {{200, `{"total_count":0,"check_suites":[]}`}},
	}}

	stdout, err := runCifail(t, f, "wait", "-R", "o/r", "--pr", "9", "--interval", "1ms")
	if err != nil || !strings.HasPrefix(stdout, "success · 1 run · ") || !strings.Contains(stdout, " · 2222222\n") {
		t.Errorf("wait --pr: err = %v, stdout = %q, want the green verdict of 2222222", err, stdout)
	}

	stdout, err = runCifail(t, f, "-R", "o/r", "--pr", "9")
	if code := core.ExitCode(err); code != int(core.CodeNoFailure) || stdout != "" {
		t.Errorf("cifail --pr: exit = %d (%v), stdout = %q, want 1 and nothing: the failure is of the commit before", code, err, stdout)
	}
}

// The whole command, on a commit with two runs of one workflow that one event
// started. The run list's workflow_id and event have to reach wait, or no run
// replaces another. The suite of the older run is there too, as on GitHub.
func TestWaitJudgesAWorkflowByItsNewestRun(t *testing.T) {
	const sha = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	for _, tc := range []struct {
		name         string
		older, newer string
		exit         int
		want         string
	}{
		{"the older run is red and the newer one green", "failure", "success", 0,
			"success · 1 run · 0s · 1c27b08\n" +
				"success: ci\n" +
				"note: 1 older run(s) of this commit are left out: a newer run of the same workflow and event replaced each\n"},
		{"the newer run is red", "success", "failure", 1,
			"failure · 1 run · 0s · 1c27b08\n" +
				"failure: ci (pull_request)\n" +
				"  job \"build\" step 5 \"go test\"\n" +
				"    failure: exit code 1\n" +
				"note: 1 older run(s) of this commit are left out: a newer run of the same workflow and event replaced each; " +
				"ci: no log excerpts: GitHub no longer has the logs of run 7 (410 Gone)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := redRun7(answer{410, "{}"})
			f.answers["/actions/runs?head_sha="+sha] = []answer{{200, fmt.Sprintf(`{"total_count":2,"workflow_runs":[
				{"id":7,"workflow_id":5,"check_suite_id":70,"name":"ci","event":"pull_request","status":"completed","conclusion":%q},
				{"id":6,"workflow_id":5,"check_suite_id":60,"name":"ci","event":"pull_request","status":"completed","conclusion":%q}]}`,
				tc.newer, tc.older)}}
			f.answers["/commits/"+sha+"/check-suites"] = []answer{{200, fmt.Sprintf(`{"total_count":2,"check_suites":[
				{"id":70,"status":"completed","conclusion":%q,"app":{"slug":"github-actions"}},
				{"id":60,"status":"completed","conclusion":%q,"app":{"slug":"github-actions"}}]}`, tc.newer, tc.older)}}
			stdout, err := runCifail(t, f, "wait", "-R", "o/r", "--sha", sha, "--interval", "1ms")
			if code := core.ExitCode(err); code != tc.exit || stdout != tc.want {
				t.Errorf("exit = %d (%v), want %d; stdout:\n%s\nwant:\n%s", code, err, tc.exit, stdout, tc.want)
			}
		})
	}
}

// The whole command on a run that the next push cancelled: with --follow it ends with the
// result of the run of that push, and without it with the cancelled run.
func TestWaitFollowsTheRunOfTheNextPush(t *testing.T) {
	const sha, next = "1111111aaaa4f5061728394a5b6c7d8e9f001122", "2222222bbbb4f5061728394a5b6c7d8e9f001122"
	runOf := func(id int, sha, status, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"workflow_id":5,"check_suite_id":%d0,"name":"ci","event":"push","status":%q,"conclusion":%q,`+
			`"head_branch":"main","head_sha":%q,"head_repository":{"full_name":"o/r"}}`, id, id, status, conclusion, sha)
	}
	list := func(runs ...string) answer {
		return answer{200, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(runs), strings.Join(runs, ","))}
	}
	const followed = "note: ci: run 7 was cancelled, and the newest run of its workflow, event and branch counts instead: run 8 of commit 2222222\n"
	for _, tc := range []struct {
		name string
		args []string
		exit int
		want string
	}{
		{"a run", []string{"--run", "7", "--follow"}, 0,
			"success · 1 run · 0s · 1111111\nsuccess: ci\n" + followed},
		{"a commit", []string{"--sha", sha, "--follow"}, 0,
			"success · 1 run · 0s · 1111111\nsuccess: ci\n" + followed},
		{"as JSON", []string{"--run", "7", "--follow", "--ndjson"}, 0,
			`{"sha":"` + sha + `","status":"completed","conclusion":"success","elapsed_s":0,` +
				`"runs":[{"id":8,"name":"ci","status":"completed","conclusion":"success","event":"push","instead_of":7,"sha":"` + next + `"}],` +
				`"budget":{"limit_bytes":0,"used_bytes":0,"omitted_lines":0},` + "\"note\":\"" + strings.TrimSuffix(strings.TrimPrefix(followed, "note: "), "\n") + "\"}\n"},
		{"without the flag", []string{"--run", "7"}, 1,
			"cancelled · 1 run · 0s · 1111111\ncancelled: ci (push)\n" +
				"note: if a newer run of the same branch cancelled the run, the same command with --follow waits for the newer one\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			was, cancelled := runOf(7, sha, "in_progress", ""), runOf(7, sha, "completed", "cancelled")
			f := &fakeGitHub{answers: map[string][]answer{
				runPath:                         {{200, was}, {200, cancelled}},
				"/actions/runs?head_sha=" + sha: {list(was), list(cancelled)},
				"/commits/" + sha + "/check-suites": {{200, `{"total_count":1,"check_suites":[` +
					`{"id":70,"status":"completed","conclusion":"cancelled","app":{"slug":"github-actions"}}]}`}},
				// GitHub lists the newer run a poll late.
				"/actions/workflows/5/runs": {list(cancelled), list(runOf(8, next, "queued", ""), cancelled),
					list(runOf(8, next, "completed", "success"), cancelled)},
			}}
			stdout, err := runCifail(t, f, append([]string{"wait", "-R", "o/r", "--interval", "1ms"}, tc.args...)...)
			if code := core.ExitCode(err); code != tc.exit || stdout != tc.want {
				t.Errorf("exit = %d (%v), want %d; stdout:\n%s\nwant:\n%s", code, err, tc.exit, stdout, tc.want)
			}
		})
	}
}

// A pull request has moved on to a new head commit when a push cancels a run of it.
func TestACancelledRunOfAPullRequestNamesTheNextCommand(t *testing.T) {
	const sha = "1111111aaaa4f5061728394a5b6c7d8e9f001122"
	run := func(id int, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"workflow_id":%d,"name":"ci-%d","event":"pull_request","status":"completed","conclusion":%q}`, id, id, id, conclusion)
	}
	older := strings.Replace(run(6, "success"), `"workflow_id":6`, `"workflow_id":7`, 1)
	f := &fakeGitHub{answers: map[string][]answer{
		"/pulls/9":                          {{200, `{"state":"closed","head":{"sha":"` + sha + `"}}`}},
		"/actions/runs?head_sha=" + sha:     {{200, `{"total_count":2,"workflow_runs":[` + run(7, "cancelled") + `,` + older + `]}`}},
		"/commits/" + sha + "/check-suites": {{200, `{"total_count":0,"check_suites":[]}`}},
	}}
	const want = "cancelled · 1 run · 0s · 1111111\ncancelled: ci-7 (pull_request)\n" +
		"note: 1 older run(s) of this commit are left out: a newer run of the same workflow and event replaced each; " +
		"if a push cancelled the run, the same command run again waits for the new head commit\n"
	stdout, err := runCifail(t, f, "wait", "-R", "o/r", "--pr", "9", "--interval", "1ms")
	if code := core.ExitCode(err); code != 1 || stdout != want {
		t.Errorf("exit = %d (%v), want 1; stdout:\n%s\nwant:\n%s", code, err, stdout, want)
	}
}

// The whole command on a pull request whose commit message kept its workflows from
// starting (glyph pull request 457, 2026-12-29): CodeQL is green, and nothing has reported
// what the base branch requires.
func TestWaitIsNotGreenWithoutTheRequiredChecks(t *testing.T) {
	const sha = "1111111aaaa4f5061728394a5b6c7d8e9f001122"
	const green = "success · 1 run · 0s · 1111111\nsuccess: CodeQL\n"
	const note = "main requires 2 check(s) that nothing has reported on this commit: build, lint / lint; possible reasons: `[skip ci]` in the commit message, " +
		"a conflict with the base branch, a path or branch filter of the workflow, or a job that has another name now"
	for _, tc := range []struct {
		name     string
		target   []string
		reported string
		exit     int
		want     string
	}{
		{"as text", []string{"--pr", "9"}, `{"name":"CodeQL","status":"completed"}`, 1,
			"missing_checks · 1 run · 0s · 1111111\nsuccess: CodeQL\nnote: " + note + "\n"},
		{"as JSON", []string{"--pr", "9", "--ndjson"}, `{"name":"CodeQL","status":"completed"}`, 1,
			`{"sha":"` + sha + `","status":"completed","conclusion":"missing_checks","elapsed_s":0,` +
				`"runs":[{"id":7,"name":"CodeQL","status":"completed","conclusion":"success","event":"dynamic"}],` +
				`"missing_checks":["build","lint / lint"],"budget":{"limit_bytes":0,"used_bytes":0,"omitted_lines":0},"note":"` + note + "\"}\n"},
		{"all have reported", []string{"--pr", "9"}, `{"name":"build","status":"completed"},{"name":"lint / lint","status":"completed"}`, 0, green},
		// A commit has no base branch.
		{"the commit by its sha", []string{"--sha", sha}, `{"name":"CodeQL","status":"completed"}`, 0, green},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeGitHub{answers: map[string][]answer{
				"/pulls/9":                          {{200, `{"state":"open","base":{"ref":"main"},"head":{"sha":"` + sha + `"}}`}},
				"/branches/main":                    {{200, `{"protection":{"required_status_checks":{"contexts":["build","lint / lint"]}}}`}},
				"/commits/" + sha + "/check-runs":   {{200, `{"total_count":` + strconv.Itoa(strings.Count(tc.reported, "name")) + `,"check_runs":[` + tc.reported + `]}`}},
				"/commits/" + sha + "/status":       {{200, `{"total_count":0,"statuses":[]}`}},
				"/commits/" + sha + "/check-suites": {{200, `{"total_count":0,"check_suites":[]}`}},
				"/actions/runs?head_sha=" + sha: {{200, `{"total_count":1,"workflow_runs":[
					{"id":7,"workflow_id":5,"name":"CodeQL","event":"dynamic","status":"completed","conclusion":"success"}]}`}},
			}}
			withStartupGrace(t, 5*time.Millisecond)
			stdout, err := runCifail(t, f, append([]string{"wait", "-R", "o/r", "--interval", "1ms"}, tc.target...)...)
			if code := core.ExitCode(err); code != tc.exit || stdout != tc.want {
				t.Errorf("exit = %d (%v), want %d; stdout:\n%s\nwant:\n%s", code, err, tc.exit, stdout, tc.want)
			}
		})
	}
}

// The runs of one pull request would then be of two commits, and it is merged on one.
func TestFollowIsRefusedWithAPullRequest(t *testing.T) {
	stdout, err := runCifail(t, &fakeGitHub{}, "wait", "-R", "o/r", "--pr", "9", "--follow")
	if code := core.ExitCode(err); code != int(core.CodeUsage) || stdout != "" || !strings.Contains(err.Error(), "`cifail wait --pr 9` waits for the new head commit") {
		t.Errorf("exit = %d (%v), stdout = %q, want 2 and the command to run instead", code, err, stdout)
	}
}

// withStartupGrace lets a test end a call with a --max-block of milliseconds, which is
// under the least value the flag takes.
func withStartupGrace(t *testing.T, d time.Duration) {
	t.Helper()
	old := startupGrace
	startupGrace = d
	t.Cleanup(func() { startupGrace = old })
}

func withWaitFlags(t *testing.T) {
	t.Helper()
	resetWaitFlags()
	t.Cleanup(resetWaitFlags)
}

func resetWaitFlags() {
	waitRepo = ""
	waitBudget, waitContext = 4096, 3
	waitTimeout, waitMaxBlock, waitInterval = time.Minute, time.Minute, time.Second
	waitSHA, waitRun, waitPR = "", 0, 0
	waitJSON, waitNDJSON, waitFollow = false, false, false
}
