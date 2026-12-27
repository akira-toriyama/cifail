package cli

import (
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/model"
)

func run(name, status, conclusion string) model.RunOutcome {
	return model.RunOutcome{ID: 1, Name: name, Status: status, Conclusion: conclusion,
		Event: "push", HTMLURL: "https://github.com/o/r/actions/runs/" + name}
}

func unfinished(r model.RunOutcome, jobs ...model.UnfinishedJob) model.RunOutcome {
	r.UnfinishedJobs = append([]model.UnfinishedJob{}, jobs...)
	return r
}

// The text is the default output of `cifail wait`, read as it is by the caller:
// each case pins the whole rendering, so a change to it is a visible diff here.
func TestVerdictText(t *testing.T) {
	const sha = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	cases := []struct {
		name string
		v    model.Verdict
		want string
	}{
		{
			name: "green stays two lines whatever the run count",
			v: model.Verdict{SHA: sha, Status: "completed", Conclusion: "success", ElapsedS: 156,
				Runs: []model.RunOutcome{run("ci", "completed", "success"), run("lint", "completed", "success"),
					run("ci", "completed", "success"), run("release", "completed", "success")}},
			want: "success · 4 runs · 156s · 1c27b08\n" +
				"success: ci ×2, lint, release\n",
		},
		{
			name: "red: the failed run gets a block, the rest one line per conclusion",
			v: model.Verdict{SHA: sha, Status: "completed", Conclusion: "failure", ElapsedS: 916,
				Budget: model.Budget{LimitBytes: 8192, UsedBytes: 5016, OmittedLines: 245},
				Runs: []model.RunOutcome{
					run("lint", "completed", "success"),
					{ID: 2, Name: "ci", Status: "completed", Conclusion: "failure", Event: "push",
						HTMLURL: "https://github.com/o/r/actions/runs/2",
						Jobs: []model.Job{{Name: "test (ubuntu-latest)", Conclusion: "failure",
							FailedSteps: []model.FailedStep{{Number: 5, Name: "go test", OmittedLines: 245,
								Annotations: []model.Annotation{
									{Level: "failure", Message: "Process completed with exit code 1."},
									{Level: "failure", Path: "internal/x.go", StartLine: 12, Message: "undefined: y"},
									{Level: "failure", Path: "internal/x.go", StartLine: 12, Message: "undefined: y"}},
								Excerpts: []model.Excerpt{
									{StartLine: 40, Reason: "match", Lines: []string{"\x1b[31m--- FAIL: TestX\x1b[0m", "    x_test.go:9: got 1"}},
									{StartLine: 300, Reason: "tail", Lines: []string{"FAIL"}}}}}}}},
					run("docs", "completed", "skipped"),
					run("release", "completed", "success"),
				}},
			want: "failure · 4 runs · 916s · 1c27b08\n" +
				"failure: ci (push) https://github.com/o/r/actions/runs/2\n" +
				"  job \"test (ubuntu-latest)\" step 5 \"go test\" (245 lines omitted)\n" +
				"    failure: Process completed with exit code 1.\n" +
				"    failure internal/x.go:12: undefined: y\n" +
				"    log line 40 (match):\n" +
				"      --- FAIL: TestX\n" +
				"          x_test.go:9: got 1\n" +
				"    log line 300 (tail):\n" +
				"      FAIL\n" +
				"success: lint, release\n" +
				"skipped: docs\n" +
				"budget: 5016 of 8192 bytes used, 245 log lines omitted (raise --budget-bytes for more)\n",
		},
		{
			name: "a red run with no step logs keeps its URL and the note",
			v: model.Verdict{SHA: sha, Status: "completed", Conclusion: "failure", ElapsedS: 3,
				Note: "ci: startup_failure (see https://github.com/o/r/actions/runs/ci)",
				Runs: []model.RunOutcome{run("ci", "completed", "startup_failure")}},
			want: "failure · 1 run · 3s · 1c27b08\n" +
				"startup_failure: ci (push) https://github.com/o/r/actions/runs/ci\n" +
				"note: ci: startup_failure (see https://github.com/o/r/actions/runs/ci)\n",
		},
		{
			name: "cancelled is red and gets a block",
			v: model.Verdict{SHA: sha, Status: "completed", Conclusion: "cancelled", ElapsedS: 30,
				Runs: []model.RunOutcome{run("ci", "completed", "cancelled"), run("lint", "completed", "success")}},
			want: "cancelled · 2 runs · 30s · 1c27b08\n" +
				"cancelled: ci (push) https://github.com/o/r/actions/runs/ci\n" +
				"success: lint\n",
		},
		{
			name: "pending names the unfinished runs and says to run again",
			v: model.Verdict{SHA: sha, Status: "in_progress", Conclusion: "pending", ElapsedS: 661,
				Runs: []model.RunOutcome{run("lint", "completed", "success"), run("build", "queued", ""),
					run("ci", "in_progress", "")}},
			want: "pending · 3 runs · 661s · 1c27b08\n" +
				"queued: build (push) https://github.com/o/r/actions/runs/build\n" +
				"in_progress: ci (push) https://github.com/o/r/actions/runs/ci\n" +
				"success: lint\n" +
				"next: not finished within this call; run the same command again to keep waiting\n",
		},
		{
			name: "an unfinished run names its unfinished jobs, one per line",
			v: model.Verdict{SHA: sha, Status: "in_progress", Conclusion: "pending", ElapsedS: 1116,
				Note: "more jobs can be left",
				Runs: []model.RunOutcome{
					unfinished(run("build", "queued", ""), model.UnfinishedJob{ID: 1, Name: "test (macos)", Status: "queued"}),
					unfinished(run("ci", "in_progress", ""), model.UnfinishedJob{ID: 2, Name: "vet", Status: "in_progress"},
						model.UnfinishedJob{ID: 3, Name: `say "hi"`, Status: "waiting", HTMLURL: "https://github.com/o/r/actions/runs/ci/job/3"}),
					// GitHub answered, and lists no job of this run that has not finished.
					unfinished(run("docs", "in_progress", "")),
					run("lint", "completed", "success")}},
			want: "pending · 4 runs · 1116s · 1c27b08\n" +
				"queued: build (push) https://github.com/o/r/actions/runs/build\n" +
				"  job \"test (macos)\" queued\n" +
				"in_progress: ci (push) https://github.com/o/r/actions/runs/ci\n" +
				"  job \"vet\" in_progress\n" +
				"  job \"say \\\"hi\\\"\" waiting\n" +
				"in_progress: docs (push) https://github.com/o/r/actions/runs/docs\n" +
				"success: lint\n" +
				"note: more jobs can be left\n" +
				"next: not finished within this call; run the same command again to keep waiting\n",
		},
		{
			name: "an unlisted run is a block with the checks page, and the note says why",
			v: model.Verdict{SHA: sha, Status: "in_progress", Conclusion: "pending", ElapsedS: 120,
				Note: "the run list did not return 1 run(s) of this commit; each is reported from its check suite, without logs",
				Runs: []model.RunOutcome{run("lint", "completed", "success"),
					{Name: "unlisted run (check suite 20)", Status: "queued", Unlisted: true,
						HTMLURL: "https://github.com/o/r/commit/1c27b08/checks?check_suite_id=20"}}},
			want: "pending · 2 runs · 120s · 1c27b08\n" +
				"queued: unlisted run (check suite 20) https://github.com/o/r/commit/1c27b08/checks?check_suite_id=20\n" +
				"success: lint\n" +
				"note: the run list did not return 1 run(s) of this commit; each is reported from its check suite, without logs\n" +
				"next: not finished within this call; run the same command again to keep waiting\n",
		},
		{
			// The green run began long before the one that --timeout counts from.
			name: "timed_out says what --timeout counts from, and the one that waits",
			v: model.Verdict{SHA: sha, Status: "in_progress", Conclusion: "timed_out", ElapsedS: 90000, UnfinishedS: 605,
				Runs: []model.RunOutcome{run("build", "queued", ""), run("nightly", "completed", "success")}},
			want: "timed_out · 2 runs · 90000s · 1c27b08\n" +
				"queued: build (push) https://github.com/o/r/actions/runs/build\n" +
				"success: nightly\n" +
				"next: --timeout 9m counts from the start of the earliest unfinished run, not from this call, " +
				"and that run has been going for 10m5s; to keep waiting, run the same command with --timeout 1h11m " +
				"(--max-block, now 30m, is how long one call waits)\n",
		},
		{
			name: "no_runs carries the note",
			v: model.Verdict{SHA: sha, Status: "completed", Conclusion: "no_runs", Runs: []model.RunOutcome{},
				Note: "no workflow runs found for this sha"},
			want: "no_runs · 0 runs · 0s · 1c27b08\n" +
				"note: no workflow runs found for this sha\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := verdictText(tc.v, 9*time.Minute, 30*time.Minute); got != tc.want {
				t.Errorf("verdictText mismatch\n--- got ---\n%s--- want ---\n%s", got, tc.want)
			}
		})
	}
}
