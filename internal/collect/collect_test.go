package collect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/model"
)

// fakeArchive looks a job up by its exact name, where the real archive spells some
// characters in another way.
type fakeArchive struct {
	jobLogs  map[string]string
	stepLogs map[string]map[int]string
}

func (a fakeArchive) JobLog(name string) (string, bool) { s, ok := a.jobLogs[name]; return s, ok }

func (a fakeArchive) StepLog(name string, n int) (string, bool) {
	if m, ok := a.stepLogs[name]; ok {
		s, ok := m[n]
		return s, ok
	}
	return "", false
}

type fakeGH struct {
	run        model.Run
	resolveErr error
	failedJobs []gh.FailedJob
	allJobs    []gh.JobResult
	archive    logArchive
	logErr     error
	logsByID   map[int64]string // a job without an entry has no log
	byIDErr    error
	anns       map[int64][]model.Annotation
	annErr     error
}

func (f fakeGH) ResolveRedRun(context.Context, gh.Target) (model.Run, error) {
	return f.run, f.resolveErr
}
func (f fakeGH) FailedJobs(context.Context, int64) ([]gh.FailedJob, error) {
	return f.failedJobs, nil
}
func (f fakeGH) AllJobs(context.Context, int64) ([]gh.JobResult, error) {
	return f.allJobs, nil
}
func (f fakeGH) FetchLogs(context.Context, int64) (logArchive, error) { return f.archive, f.logErr }
func (f fakeGH) JobLogByID(_ context.Context, jobID int64) (string, bool, error) {
	s, ok := f.logsByID[jobID]
	return s, ok, f.byIDErr
}
func (f fakeGH) Annotations(_ context.Context, jobID int64) ([]model.Annotation, error) {
	return f.anns[jobID], f.annErr
}

func TestCollectJobWithNoStepsUsesJobLog(t *testing.T) {
	f := fakeGH{
		run:        model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 9, Name: "build", Conclusion: "failure"}},
		archive:    fakeArchive{jobLogs: map[string]string{"build": "##[error]boom"}},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if err != nil {
		t.Fatalf("collectFrom: %v", err)
	}
	if len(res.Jobs) != 1 || len(res.Jobs[0].FailedSteps) != 1 {
		t.Fatalf("jobs = %+v, want one job with one synthetic step", res.Jobs)
	}
	if got := res.Jobs[0].FailedSteps[0].Name; got != "(job log)" {
		t.Errorf("step name = %q, want %q", got, "(job log)")
	}
}

// Without the times of the steps, the job log cannot be cut.
func TestCollectMissingStepFileAttachesJobLogToLastStep(t *testing.T) {
	f := fakeGH{
		run: model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 9, Name: "build", Conclusion: "failure", Steps: []gh.FailedStep{
			{Number: 3, Name: "compile"},
			{Number: 5, Name: "test"},
		}}},
		archive: fakeArchive{jobLogs: map[string]string{"build": "prep\n##[error]exit code 1\ndone"}},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if err != nil {
		t.Fatalf("collectFrom: %v", err)
	}
	steps := res.Jobs[0].FailedSteps
	if len(steps) != 2 {
		t.Fatalf("got %d steps, want 2", len(steps))
	}
	if len(steps[0].Excerpts) != 0 {
		t.Errorf("step %d got excerpts %+v, want none (job log must attach to the last step only)", steps[0].Number, steps[0].Excerpts)
	}
	if !excerptsContain(steps[1].Excerpts, "exit code 1") {
		t.Errorf("last step excerpts = %+v, want the fallback job log", steps[1].Excerpts)
	}
	want := `job "build": its log could not be cut by the times of its steps: step 3 "compile" has no excerpts, step 5 "test" has excerpts of the whole job log`
	if res.Note != want {
		t.Errorf("note:\n got %s\nwant %s", res.Note, want)
	}
}

// An archive older than an hour or so has no file per step.
func TestCollectCutsEachFailedStepOutOfTheJobLog(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 12, 21, 6, 31, sec, 0, time.UTC) }
	f := fakeGH{
		run: model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 9, Name: "build", Conclusion: "failure", Steps: []gh.FailedStep{
			{Number: 2, Name: "lint", StartedAt: at(10), CompletedAt: at(12)},
			{Number: 4, Name: "test", StartedAt: at(14), CompletedAt: at(20)},
		}}},
		archive: fakeArchive{jobLogs: map[string]string{"build": strings.Join([]string{
			"2026-12-21T06:31:05.1000000Z Current runner version",
			"2026-12-21T06:31:10.1000000Z ##[group]Run lint",
			"2026-12-21T06:31:12.1000000Z ##[error]lint failed",
			"2026-12-21T06:31:13.1000000Z ##[group]Run build",
			"2026-12-21T06:31:14.1000000Z ##[group]Run test",
			"2026-12-21T06:31:20.1000000Z ##[error]test failed",
			"2026-12-21T06:31:21.1000000Z Post job cleanup.", ""}, "\n")}},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if err != nil {
		t.Fatalf("collectFrom: %v", err)
	}
	for i, want := range [][]string{{"##[group]Run lint", "##[error]lint failed"}, {"##[group]Run test", "##[error]test failed"}} {
		if got := excerptLines(res.Jobs[0].FailedSteps[i].Excerpts); !slices.Equal(got, want) {
			t.Errorf("step %d lines = %q, want %q", res.Jobs[0].FailedSteps[i].Number, got, want)
		}
	}
	if res.Note != "" {
		t.Errorf("note = %q, want none", res.Note)
	}
}

// The archive does not say which of two jobs with one name a file belongs to, and it has
// no file of a job that a rerun left out (ridge run 49598919809).
func TestCollectAsksForTheLogByIDWhenTheArchiveCannotTell(t *testing.T) {
	archive := fakeArchive{
		jobLogs:  map[string]string{"build": "log of the other build"},
		stepLogs: map[string]map[int]string{"build": {3: "step of the other build"}},
	}
	for _, tc := range []struct {
		name string
		job  gh.FailedJob
	}{
		{"shared name", gh.FailedJob{ID: 9, Name: "build", SharesLogName: true}},
		{"shared name with a failed step", gh.FailedJob{ID: 9, Name: "build", SharesLogName: true, Steps: []gh.FailedStep{{Number: 3, Name: "make"}}}},
		{"not in the archive", gh.FailedJob{ID: 9, Name: "contract"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{run: model.Run{ID: 1, Conclusion: "failure"}, failedJobs: []gh.FailedJob{tc.job}, archive: archive,
				logsByID: map[int64]string{9: "##[error]own log"}}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if got := excerptLines(res.Jobs[0].FailedSteps[0].Excerpts); !slices.Equal(got, []string{"##[error]own log"}) {
				t.Errorf("lines = %q, want the job's own log", got)
			}

			f.logsByID = nil
			res, err = collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if got := excerptLines(res.Jobs[0].FailedSteps[0].Excerpts); len(got) != 0 {
				t.Errorf("lines = %q, want none", got)
			}
			if want := fmt.Sprintf("job %q: no log excerpts: GitHub has no log of this job", tc.job.Name); res.Note != want {
				t.Errorf("note = %q, want %q", res.Note, want)
			}
		})
	}
}

// One job's log that cannot be fetched counts like the archive: an error for a caller
// that asked for the logs, and next to a result for one that can use the rest.
func TestCollectJobLogRequestFails(t *testing.T) {
	down := &core.TransientError{Err: core.APIf("502")}
	f := fakeGH{
		run:        model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 8, Name: "lint"}, {ID: 9, Name: "build"}},
		archive:    fakeArchive{jobLogs: map[string]string{"build": "##[error]boom"}},
		byIDErr:    down,
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if res != nil || !errors.Is(err, down) {
		t.Fatalf("got (%+v, %v), want only the error", res, err)
	}

	res, err = collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), true)
	if res == nil || !errors.Is(err, down) {
		t.Fatalf("got (%+v, %v), want a result and the error", res, err)
	}
	if want := `job "lint": no log excerpts: 502`; res.Note != want {
		t.Errorf("note = %q, want %q", res.Note, want)
	}
	if got := excerptLines(res.Jobs[1].FailedSteps[0].Excerpts); !slices.Equal(got, []string{"##[error]boom"}) {
		t.Errorf("lines of the other job = %q, want its log", got)
	}
}

// The note of a run with no failing job names the cause. "a job no runner picked up" is
// cifail's own build run 49533515211 (2026-12-15), which the note used to call a
// workflow-file syntax error. The reasons of the cancelled runs are those of
// akira-toriyama/facet run 51217970257 and denoland/deno run 51017307983.
func TestCollectNoFailingJobNote(t *testing.T) {
	notAcquired := []model.Annotation{
		{Level: "notice", Message: "Due to capacity constraints, jobs may queue longer."},
		{Level: "failure", Message: "The job was not acquired by Runner of type hosted even after multiple attempts"},
	}
	var matrix []gh.JobResult
	for id := range int64(12) {
		matrix = append(matrix, gh.JobResult{ID: id, Name: "t", Conclusion: "cancelled"})
	}
	for _, tc := range []struct {
		name       string
		conclusion string // "" is failure
		jobs       []gh.JobResult
		anns       map[int64][]model.Annotation
		want       string
	}{
		{
			name: "no job at all",
			want: "this run failed without starting a job — usually a workflow-file syntax error; open html_url for details",
		},
		{
			name: "a job no runner picked up",
			jobs: []gh.JobResult{{ID: 8, Name: "lint", Conclusion: "success"}, {ID: 9, Name: "test (macos-latest)", Conclusion: "cancelled"}},
			anns: map[int64][]model.Annotation{9: notAcquired},
			want: "no job of this run failed: job \"test (macos-latest)\" was cancelled (The job was not acquired by Runner of type hosted even after multiple attempts); `gh run rerun 1 --failed` runs the cancelled jobs again",
		},
		{
			name: "a cancelled job without an annotation",
			jobs: []gh.JobResult{{ID: 9, Name: "test", Conclusion: "cancelled"}},
			want: "no job of this run failed: job \"test\" was cancelled; `gh run rerun 1 --failed` runs the cancelled jobs again",
		},
		{
			name: "neither failed nor cancelled",
			jobs: []gh.JobResult{{ID: 8, Name: "lint", Conclusion: "success"}},
			want: "this run failed with no failing job; open html_url for details",
		},
		{
			name:       "a run that could not start",
			conclusion: "startup_failure",
			want:       "this run failed without starting a job — usually a workflow-file syntax error; open html_url for details",
		},
		{
			name:       "a run cancelled for a newer one",
			conclusion: "cancelled",
			jobs:       []gh.JobResult{{ID: 8, Name: "bite", Conclusion: "success"}, {ID: 9, Name: "build", Conclusion: "cancelled"}},
			anns:       map[int64][]model.Annotation{9: {{Level: "failure", Message: "Canceling since a higher priority waiting request for build-1 exists"}}},
			want:       `no job of this run failed: job "build" was cancelled (Canceling since a higher priority waiting request for build-1 exists)`,
		},
		{
			name:       "a job over its time limit",
			conclusion: "cancelled",
			jobs:       []gh.JobResult{{ID: 9, Name: "test", Conclusion: "cancelled"}},
			anns: map[int64][]model.Annotation{9: {
				{Level: "failure", Message: "The job has exceeded the maximum execution time of 30m0s"},
				{Level: "warning", Message: "Node.js 20 is deprecated."},
				{Level: "failure", Message: "The operation was canceled."}}},
			want: `no job of this run failed: job "test" was cancelled (The job has exceeded the maximum execution time of 30m0s)`,
		},
		{
			name:       "a run cancelled before its first job",
			conclusion: "cancelled",
			want:       "this run was cancelled without starting a job; open html_url for details",
		},
		{
			name:       "a run that timed out with no job to show for it",
			conclusion: "timed_out",
			jobs:       []gh.JobResult{{ID: 8, Name: "lint", Conclusion: "success"}},
			want:       "this run timed out with no failing job; open html_url for details",
		},
		{
			name:       "a cancelled matrix",
			conclusion: "cancelled",
			jobs:       matrix,
			want:       "no job of this run failed: " + strings.Repeat(`job "t" was cancelled, `, 10) + "and 2 more",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{run: model.Run{ID: 1, Conclusion: cmp.Or(tc.conclusion, "failure")}, allJobs: tc.jobs, anns: tc.anns}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if res.Note != tc.want {
				t.Errorf("note:\n got %s\nwant %s", res.Note, tc.want)
			}
		})
	}
}

// The jobs are those of akira-toriyama/dotfiles run 51194778870, where ci-gate failed
// because the smoke job was cancelled.
func TestCollectCancelledRunWithAFailedGateJob(t *testing.T) {
	f := fakeGH{
		failedJobs: []gh.FailedJob{{ID: 9, Name: "ci-gate", Conclusion: "failure"}},
		allJobs:    []gh.JobResult{{ID: 8, Name: "smoke", Conclusion: "cancelled"}, {ID: 9, Name: "ci-gate", Conclusion: "failure"}},
		archive:    fakeArchive{jobLogs: map[string]string{"ci-gate": "##[error]Process completed with exit code 1."}},
		anns:       map[int64][]model.Annotation{8: {{Level: "failure", Message: "Canceling since a newer run exists"}}},
	}
	for conclusion, want := range map[string]string{
		"cancelled": `job "smoke" was cancelled (Canceling since a newer run exists)`,
		"failure":   "",
	} {
		f.run = model.Run{ID: 1, Conclusion: conclusion}
		res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
		if err != nil {
			t.Fatalf("collectFrom: %v", err)
		}
		if len(res.Jobs) != 1 || !excerptsContain(res.Jobs[0].FailedSteps[0].Excerpts, "exit code 1") {
			t.Errorf("%s: jobs = %+v, want ci-gate with its log", conclusion, res.Jobs)
		}
		if res.Note != want {
			t.Errorf("%s: note = %q, want %q", conclusion, res.Note, want)
		}
	}
}

func TestCollectSaysThatAReasonCouldNotBeRead(t *testing.T) {
	f := fakeGH{
		run:     model.Run{ID: 1, Conclusion: "cancelled"},
		allJobs: []gh.JobResult{{ID: 8, Name: "a", Conclusion: "cancelled"}, {ID: 9, Name: "b", Conclusion: "cancelled"}},
		annErr:  core.APIf("GitHub API 502\nBad Gateway"),
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if err != nil {
		t.Fatalf("collectFrom: %v", err)
	}
	want := `no job of this run failed: job "a" was cancelled, job "b" was cancelled; not every reason could be read: GitHub API 502 Bad Gateway`
	if res.Note != want {
		t.Errorf("note:\n got %s\nwant %s", res.Note, want)
	}
}

// Jobs must be [] and not null, so that a caller can iterate over it.
func TestCollectZeroFailingJobsSetsNote(t *testing.T) {
	f := fakeGH{run: model.Run{ID: 1, Conclusion: "failure", HTMLURL: "u"}}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if err != nil {
		t.Fatalf("collectFrom: %v", err)
	}
	if res.Note == "" {
		t.Error("Note should explain the zero-failing-job run")
	}
	if res.Jobs == nil {
		t.Error("Jobs must be non-nil so it renders as []")
	}
	if len(res.Jobs) != 0 {
		t.Errorf("Jobs = %+v, want empty", res.Jobs)
	}
}

// A job can fail while another job of its run still waits for a runner. The archive of
// such a run answers 404, so asking for it would end the collection (glyph-livefire run
// 51541689350, 2026-12-24).
func TestCollectReadsTheFailedJobsOfAnUnfinishedRun(t *testing.T) {
	unfinished := &core.UnfinishedRunError{Err: core.NoFailuref("run 1 has not finished: `cifail wait --run 1` waits for it")}
	red := gh.JobResult{ID: 9, Name: "red", Status: "completed", Conclusion: "failure"}
	for _, tc := range []struct {
		name string
		jobs []gh.JobResult
		left string
	}{
		{"one job waits for a runner", []gh.JobResult{{ID: 7, Name: "queued", Status: "queued"}, red},
			"1 of the 2 jobs listed so far has not finished"},
		{"two jobs go on", []gh.JobResult{{ID: 7, Name: "queued", Status: "queued"}, {ID: 8, Name: "running", Status: "in_progress"}, red},
			"2 of the 3 jobs listed so far have not finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{
				run:        model.Run{ID: 1, Status: "queued"},
				resolveErr: unfinished,
				failedJobs: []gh.FailedJob{{ID: 9, Name: "red", Conclusion: "failure"}},
				allJobs:    tc.jobs,
				logErr:     core.APIf("404 for the archive"),
				logsByID:   map[int64]string{9: "##[error]boom"},
			}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if res.Run.Status != "queued" || len(res.Jobs) != 1 || res.Jobs[0].Name != "red" {
				t.Fatalf("result = %+v, want the queued run with its failed job", res)
			}
			if got := excerptLines(res.Jobs[0].FailedSteps[0].Excerpts); !slices.Equal(got, []string{"##[error]boom"}) {
				t.Errorf("lines = %q, want the log of the job, asked for by id", got)
			}
			want := "run 1 has not finished: `cifail wait --run 1` waits for it; the jobs here are those that have failed so far, and " + tc.left
			if res.Note != want {
				t.Errorf("note:\n got %s\nwant %s", res.Note, want)
			}
		})
	}
}

// A job over its time limit ends cancelled while another job of its run still waits for a
// runner, and prq names `cifail --run` for its check. The answer used to wait for the end
// of the run: exit 1 when no job had failed, and the log of a failed job without the
// reason when one had (glyph-livefire runs 51613153338 and 51613153333, 2026-12-25).
func TestCollectNamesTheCancelledJobsOfAnUnfinishedRun(t *testing.T) {
	unfinished := &core.UnfinishedRunError{Err: core.NoFailuref("run 1 has not finished: `cifail wait --run 1` waits for it")}
	waiting := gh.JobResult{ID: 7, Name: "queued", Status: "queued"}
	slow := gh.JobResult{ID: 8, Name: "slow", Status: "completed", Conclusion: "cancelled"}
	const reason = `job "slow" was cancelled (The job has exceeded the maximum execution time of 1m0s)`
	for _, tc := range []struct {
		name   string
		failed []gh.FailedJob
		jobs   []gh.JobResult
		want   string
	}{
		{
			name: "no job has failed",
			jobs: []gh.JobResult{waiting, slow},
			want: "run 1 has not finished: `cifail wait --run 1` waits for it; no job of it has failed so far, and 1 of the 2 jobs listed so far has not finished; " + reason,
		},
		{
			name:   "a job has failed too",
			failed: []gh.FailedJob{{ID: 9, Name: "red", Conclusion: "failure"}},
			jobs:   []gh.JobResult{waiting, slow, {ID: 9, Name: "red", Status: "completed", Conclusion: "failure"}},
			want:   "run 1 has not finished: `cifail wait --run 1` waits for it; the jobs here are those that have failed so far, and 1 of the 3 jobs listed so far has not finished; " + reason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{
				run:        model.Run{ID: 1, Status: "queued"},
				resolveErr: unfinished,
				failedJobs: tc.failed,
				allJobs:    tc.jobs,
				logErr:     core.APIf("404 for the archive"),
				logsByID:   map[int64]string{9: "##[error]boom"},
				anns: map[int64][]model.Annotation{8: {
					{Level: "failure", Message: "The job has exceeded the maximum execution time of 1m0s"},
					{Level: "failure", Message: "The operation was canceled."}}},
			}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if res.Note != tc.want {
				t.Errorf("note:\n got %s\nwant %s", res.Note, tc.want)
			}
			// Jobs must be [] and not null also here.
			if res.Run.Status != "queued" || res.Jobs == nil || len(res.Jobs) != len(tc.failed) {
				t.Fatalf("result = %+v, want the queued run with %d jobs", res, len(tc.failed))
			}
			for _, j := range res.Jobs {
				if got := excerptLines(j.FailedSteps[0].Excerpts); !slices.Equal(got, []string{"##[error]boom"}) {
					t.Errorf("lines of %q = %q, want its log", j.Name, got)
				}
			}
		})
	}
}

func TestCollectLeavesAnUnfinishedRunWithoutAFailedOrCancelledJobToItsError(t *testing.T) {
	unfinished := &core.UnfinishedRunError{Err: core.NoFailuref("run 1 has not finished")}
	f := fakeGH{
		run:        model.Run{ID: 1, Status: "in_progress"},
		resolveErr: unfinished,
		allJobs:    []gh.JobResult{{ID: 7, Name: "lint", Status: "completed", Conclusion: "success"}, {ID: 8, Name: "build", Status: "in_progress"}},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if res != nil || !errors.Is(err, unfinished) || core.ExitCode(err) != int(core.CodeNoFailure) {
		t.Fatalf("got (%+v, %v), want only the error of the unfinished run, with code 1", res, err)
	}
}

// wait asks about a run that a poll showed finished and red. One that is not was started
// again since. The job that has failed in the new attempt is not the answer, and neither
// is the error of a run that did not fail: wait exited 1 on it, the code of a red CI, for
// a run that had finished green.
func TestCollectPartialTakesNoRunThatWasStartedAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  model.Run
		miss error
	}{
		{"the new attempt is going, and a job of it has failed", model.Run{ID: 1, Status: "in_progress"},
			&core.UnfinishedRunError{Err: core.NoFailuref("run 1 has not finished")}},
		{"the new attempt has finished green", model.Run{ID: 1, Status: "completed", Conclusion: "success"},
			core.NoFailuref("run 1 did not fail")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{
				run:        tc.run,
				resolveErr: tc.miss,
				failedJobs: []gh.FailedJob{{ID: 9, Name: "red", Conclusion: "failure"}},
				allJobs:    []gh.JobResult{{ID: 8, Name: "build", Status: "in_progress"}, {ID: 9, Name: "red", Status: "completed", Conclusion: "failure"}},
				logsByID:   map[int64]string{9: "##[error]boom"},
			}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), true)
			again, ok := errors.AsType[*core.StartedAgainError](err)
			if res != nil || !ok || again.Status != tc.run.Status || again.Conclusion != tc.run.Conclusion {
				t.Fatalf("got (%+v, %v), want only a StartedAgainError with the run as it is now", res, err)
			}
			// One that got out of wait must not read as a red CI.
			if code := core.ExitCode(err); code != int(core.CodeAPI) {
				t.Errorf("code = %d, want %d", code, core.CodeAPI)
			}
			// `cifail --run` has seen no attempt before this one.
			_, err = collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
			if _, ok := errors.AsType[*core.StartedAgainError](err); ok {
				t.Errorf("Collect: err = %v, want no StartedAgainError", err)
			}
		})
	}
}

// Recheck is the second question about a run, after its jobs and its log are read.
func TestRecheck(t *testing.T) {
	read := model.Run{ID: 1, Status: "completed", Conclusion: "failure", Attempt: 2}
	limit := &core.RateLimitError{Err: core.APIf("rate limit")}
	for _, tc := range []struct {
		name  string
		now   model.Run
		err   error
		again bool
	}{
		{"the same attempt, finished the same way", read, nil, false},
		// GitHub gave the number of the attempt before for a run that was queued again
		// (glyph-livefire#273, 2026-12-24).
		{"queued again, still with the number of the attempt before", model.Run{ID: 1, Status: "queued", Attempt: 2},
			&core.UnfinishedRunError{Err: core.NoFailuref("run 1 has not finished")}, true},
		{"a newer attempt that has failed too", model.Run{ID: 1, Status: "completed", Conclusion: "failure", Attempt: 3}, nil, true},
		{"a newer attempt that was cancelled", model.Run{ID: 1, Status: "completed", Conclusion: "cancelled", Attempt: 3}, nil, true},
		{"another conclusion under the same number", model.Run{ID: 1, Status: "completed", Conclusion: "cancelled", Attempt: 2}, nil, true},
		{"a newer attempt that has passed", model.Run{ID: 1, Status: "completed", Conclusion: "success", Attempt: 3},
			core.NoFailuref("run 1 did not fail"), true},
		{"GitHub does not answer", model.Run{}, core.APIf("502"), false},
		{"the quota is used up", model.Run{}, limit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := recheck(context.Background(), fakeGH{run: tc.now, resolveErr: tc.err}, read)
			again, ok := errors.AsType[*core.StartedAgainError](err)
			if ok != tc.again {
				t.Fatalf("err = %v, want a StartedAgainError: %v", err, tc.again)
			}
			if ok && (again.Status != tc.now.Status || again.Conclusion != tc.now.Conclusion) {
				t.Errorf("StartedAgainError = %+v, want the run as it is now", again)
			}
			if !ok && !errors.Is(err, tc.err) {
				t.Errorf("err = %v, want %v", err, tc.err)
			}
		})
	}
}

// A caller that asked for the logs gets the error alone; one that can use the rest of
// the run gets both.
func TestCollectWithoutLogs(t *testing.T) {
	gone := core.APIf("the logs\nare gone")
	f := fakeGH{
		run: model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{
			{ID: 8, Name: "build", Conclusion: "failure", Steps: []gh.FailedStep{{Number: 3, Name: "compile"}, {Number: 5, Name: "test"}}},
			{ID: 9, Name: "deploy", Conclusion: "failure"},
		},
		logErr: gone,
		anns:   map[int64][]model.Annotation{8: {{Level: "failure", Message: "exit code 1"}}},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), false)
	if res != nil || !errors.Is(err, gone) {
		t.Fatalf("got (%+v, %v), want only the error", res, err)
	}

	res, err = collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), true)
	if res == nil || !errors.Is(err, gone) {
		t.Fatalf("got (%+v, %v), want a result and the error", res, err)
	}
	if res.Note != "no log excerpts: the logs are gone" {
		t.Errorf("note = %q", res.Note)
	}
	if len(res.Jobs) != 2 || len(res.Jobs[0].FailedSteps) != 2 || len(res.Jobs[1].FailedSteps) != 1 {
		t.Fatalf("jobs = %+v, want both failed jobs with their steps", res.Jobs)
	}
	if got := res.Jobs[0].FailedSteps[0].Annotations; len(got) != 1 {
		t.Errorf("annotations = %+v, want the job's own", got)
	}
	for _, j := range res.Jobs {
		for _, s := range j.FailedSteps {
			if s.Excerpts == nil || len(s.Excerpts) != 0 {
				t.Errorf("%s step %d: excerpts = %#v, want [] and not null", j.Name, s.Number, s.Excerpts)
			}
		}
	}
}

func TestCollectRateLimitedLogsGiveNoPartialResult(t *testing.T) {
	f := fakeGH{
		run:        model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 9, Name: "build", Conclusion: "failure"}},
		logErr:     &core.RateLimitError{Err: core.APIf("rate limit")},
	}
	res, err := collectFrom(context.Background(), f, gh.Target{RunID: 1}, extract.Default(), true)
	var limit *core.RateLimitError
	if res != nil || !errors.As(err, &limit) {
		t.Fatalf("got (%+v, %v), want only the rate limit", res, err)
	}
}

func TestCollectCancelledCtxSurfaces(t *testing.T) {
	f := fakeGH{
		run:        model.Run{ID: 1, Conclusion: "failure"},
		failedJobs: []gh.FailedJob{{ID: 9, Name: "build", Conclusion: "failure"}},
		archive:    fakeArchive{jobLogs: map[string]string{"build": "log"}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := collectFrom(ctx, f, gh.Target{RunID: 1}, extract.Default(), false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func excerptLines(exs []model.Excerpt) []string {
	var lines []string
	for _, e := range exs {
		lines = append(lines, e.Lines...)
	}
	return lines
}

func excerptsContain(exs []model.Excerpt, substr string) bool {
	for _, e := range exs {
		for _, l := range e.Lines {
			if strings.Contains(l, substr) {
				return true
			}
		}
	}
	return false
}
