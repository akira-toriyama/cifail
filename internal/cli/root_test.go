package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/model"
)

func withRootFlags(t *testing.T) {
	t.Helper()
	resetRootFlags()
	t.Cleanup(resetRootFlags)
}

func resetRootFlags() {
	flagRun, flagPR, flagBranch = 0, 0, ""
	flagBudget, flagContext = extract.Default().BudgetBytes, extract.Default().Context
}

func TestResolveTargetPrecedence(t *testing.T) {
	withRootFlags(t)
	cases := []struct {
		name   string
		run    int64
		pr     int
		branch string
		want   gh.Target
	}{
		{"run only", 7, 0, "", gh.Target{RunID: 7}},
		{"pr only", 0, 42, "", gh.Target{PR: 42}},
		{"branch only", 0, 0, "dev", gh.Target{Branch: "dev"}},
		{"run wins over pr and branch", 7, 42, "dev", gh.Target{RunID: 7}},
		{"pr wins over branch", 0, 42, "dev", gh.Target{PR: 42}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flagRun, flagPR, flagBranch = tc.run, tc.pr, tc.branch
			got, err := resolveTarget(context.Background(), "")
			if err != nil {
				t.Fatalf("resolveTarget: %v", err)
			}
			if got != tc.want {
				t.Errorf("resolveTarget = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRunExtractRejectsBadFlags(t *testing.T) {
	withRootFlags(t)
	cases := []struct {
		name            string
		budget, context int
	}{
		{"zero budget", 0, 3},
		{"negative budget", -1, 3},
		{"negative context", 8192, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flagBudget, flagContext = tc.budget, tc.context
			err := runExtract(nil, nil)
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
				t.Fatalf("want usage error, got %v", err)
			}
		})
	}
}

// prq names `cifail --run` for each of these runs, and it used to exit 1 with "did not
// fail" for all of them.
func TestRunFlagExplainsEveryRedRun(t *testing.T) {
	const emptyZip = "PK\x05\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"
	noJobs := answer{200, `{"total_count":0,"jobs":[]}`}
	job := func(conclusion string) answer {
		return answer{200, `{"total_count":1,"jobs":[{"id":9,"name":"build","conclusion":"` + conclusion + `"}]}`}
	}
	for _, tc := range []struct {
		name    string
		answers map[string][]answer
		note    string
		excerpt string
	}{
		{
			name: "cancelled",
			answers: map[string][]answer{runPath: {runIs("completed", "cancelled")}, runPath + "/jobs": {job("cancelled")},
				"/check-runs/9/annotations": {{200, `[{"annotation_level":"failure","message":"Canceling since a newer run exists"}]`}}},
			note: `no job of this run failed: job "build" was cancelled (Canceling since a newer run exists)`,
		},
		{
			name: "timed_out",
			answers: map[string][]answer{runPath: {runIs("completed", "timed_out")}, runPath + "/jobs": {job("timed_out")},
				logsPath: {{200, emptyZip}}, "/actions/jobs/9/logs": {{200, "still waiting"}}},
			excerpt: "still waiting",
		},
		{
			name:    "startup_failure",
			answers: map[string][]answer{runPath: {runIs("completed", "startup_failure")}, runPath + "/jobs": {noJobs}},
			note:    "this run failed without starting a job — usually a workflow-file syntax error; open html_url for details",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, err := runCifail(t, &fakeGitHub{answers: tc.answers}, "--run", "7", "-R", "o/r")
			if err != nil {
				t.Fatalf("err = %v, want exit 0", err)
			}
			var res model.Result
			if err := json.Unmarshal([]byte(stdout), &res); err != nil {
				t.Fatalf("stdout is not a result: %v\n%s", err, stdout)
			}
			if res.Run.Conclusion != tc.name || res.Note != tc.note {
				t.Errorf("conclusion = %q, note = %q, want %q and %q", res.Run.Conclusion, res.Note, tc.name, tc.note)
			}
			if !strings.Contains(stdout, tc.excerpt) {
				t.Errorf("stdout has no line %q:\n%s", tc.excerpt, stdout)
			}
		})
	}
}

// A job can have failed while the run goes on, and prq then names `cifail --run` too.
func TestRunFlagNamesWaitForAnUnfinishedRun(t *testing.T) {
	f := &fakeGitHub{answers: map[string][]answer{runPath: {runIs("in_progress", "")}}}
	stdout, err := runCifail(t, f, "--run", "7", "-R", "o/r")
	if code := core.ExitCode(err); code != 1 || stdout != "" {
		t.Errorf("exit = %d, stdout = %q, want 1 and nothing", code, stdout)
	}
	if err == nil || !strings.Contains(err.Error(), "`cifail wait --run 7 -R o/r`") {
		t.Errorf("err = %v, want it to name the wait command", err)
	}
}

func TestFlakeAndDeltaTakeOnlyAFailedRun(t *testing.T) {
	for _, command := range []string{"flake", "delta"} {
		f := &fakeGitHub{answers: map[string][]answer{runPath: {runIs("completed", "cancelled")}}}
		stdout, err := runCifail(t, f, command, "7", "-R", "o/r")
		if code := core.ExitCode(err); code != 1 || stdout != "" {
			t.Errorf("%s: exit = %d (%v), stdout = %q, want 1 and nothing", command, code, err, stdout)
		}
	}
}
