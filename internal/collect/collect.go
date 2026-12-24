// Package collect assembles the model.Result of a failing run from what gh fetches
// and extract keeps.
package collect

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/model"
)

// ghAPI lets the step-log fallbacks be tested without a network.
type ghAPI interface {
	ResolveRedRun(ctx context.Context, t gh.Target) (model.Run, error)
	FailedJobs(ctx context.Context, runID int64) ([]gh.FailedJob, error)
	AllJobs(ctx context.Context, runID int64) ([]gh.JobResult, error)
	FetchLogs(ctx context.Context, runID int64) (logArchive, error)
	JobLogByID(ctx context.Context, jobID int64) (log string, ok bool, err error)
	Annotations(ctx context.Context, jobID int64) ([]model.Annotation, error)
}

type logArchive interface {
	JobLog(jobName string) (string, bool)
	StepLog(jobName string, stepNumber int) (string, bool)
}

// ghAdapter exists because FetchLogs returns a concrete type, which keeps *gh.Client
// itself from satisfying ghAPI.
type ghAdapter struct{ *gh.Client }

func (g ghAdapter) FetchLogs(ctx context.Context, runID int64) (logArchive, error) {
	a, err := g.Client.FetchLogs(ctx, runID)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// Collect returns a core.CodeNoFailure error when the target has no run that
// gh.ResolveRedRun takes. A red run without a failed job is a result: its Note says why
// it is red. A run whose logs cannot be fetched is an error, because the logs are what
// the caller asked for.
//
// A run that gh.ResolveRedRun turns down because it has not finished is a result too,
// once a job of it has failed: the jobs that have failed so far, and a Note that says
// the run goes on. The log of a failed job is complete while another job of the run
// still waits for a runner.
func Collect(ctx context.Context, c *gh.Client, t gh.Target, cfg extract.Config) (*model.Result, error) {
	return collectFrom(ctx, ghAdapter{c}, t, cfg, false)
}

// CollectPartial is Collect for a caller that answers for a run it has seen finish red,
// which is `wait`. Such a caller has a use for the run without its logs. When only the
// logs cannot be fetched, it returns a result next to the error: the failed jobs and
// steps with their annotations, the excerpts of the jobs whose log it has, and a Note
// with the reason. A rate limit gives no such result, because the annotations would take
// more requests.
//
// A run that has not finished is no result here, whether or not a job of it has failed:
// it was started again after the caller saw it. The core.UnfinishedRunError comes back
// before a job is read.
func CollectPartial(ctx context.Context, c *gh.Client, t gh.Target, cfg extract.Config) (*model.Result, error) {
	return collectFrom(ctx, ghAdapter{c}, t, cfg, true)
}

func collectFrom(ctx context.Context, c ghAPI, t gh.Target, cfg extract.Config, partial bool) (*model.Result, error) {
	run, err := c.ResolveRedRun(ctx, t)
	unfinished, _ := errors.AsType[*core.UnfinishedRunError](err)
	// CollectPartial takes no run that has not finished.
	if err != nil && (unfinished == nil || partial) {
		return nil, err
	}

	failedJobs, err := c.FailedJobs(ctx, run.ID)
	if err != nil {
		return nil, err
	}

	result := &model.Result{Run: run, Budget: model.Budget{LimitBytes: cfg.BudgetBytes}}

	if len(failedJobs) == 0 {
		if unfinished != nil {
			return nil, unfinished
		}
		if result.Note, err = noFailingJobNote(ctx, c, run); err != nil {
			return nil, err
		}
		result.Jobs = []model.Job{}
		return result, nil
	}

	// goOn returns an error that ends the collection, and notes one that a partial result
	// can carry. The caller gets the first of those next to the result.
	var logErr error
	var notes []string
	goOn := func(err error, note string) error {
		_, limited := errors.AsType[*core.RateLimitError](err)
		if !partial || limited || ctx.Err() != nil {
			return err
		}
		if logErr == nil {
			logErr = err
		}
		notes = append(notes, note+oneLine(err))
		return nil
	}

	// GitHub answers 404 for the archive of a run until the run has finished, and gives
	// the log of a job of it that has (measured 2026-12-24 on glyph-livefire runs
	// 51541689350 and 51541689490). So each failed job of such a run is asked for by id.
	var archive logArchive = noArchive{}
	fetched := true
	if unfinished != nil {
		note, err := unfinishedNote(ctx, c, run, unfinished)
		if err != nil {
			return nil, err
		}
		notes = append(notes, note)
	} else if archive, err = c.FetchLogs(ctx, run.ID); err != nil {
		fetched = false
		if err := goOn(err, "no log excerpts: "); err != nil {
			return nil, err
		}
	}

	// One flat list, so that all steps share one budget and the last failing step
	// gets the first claim on it.
	var inputs []extract.StepInput
	var jobOf []int

	jobs := make([]model.Job, len(failedJobs))
	for ji, fj := range failedJobs {
		jobs[ji] = model.Job{ID: fj.ID, Name: fj.Name, Conclusion: fj.Conclusion, HTMLURL: fj.HTMLURL}

		steps := stepInputs(fj)
		if fetched {
			note, err := fillLogs(ctx, c, archive, fj, steps)
			if note != "" {
				notes = append(notes, note)
			}
			if err != nil {
				if err := goOn(err, fmt.Sprintf("job %q: no log excerpts: ", fj.Name)); err != nil {
					return nil, err
				}
			}
		}
		for _, in := range steps {
			inputs = append(inputs, in)
			jobOf = append(jobOf, ji)
		}
	}

	// A gate job, which fails because another job was cancelled, can be the only failed
	// job of a cancelled run. Its log does not say why that job was cancelled
	// (akira-toriyama/dotfiles run 51194778870).
	if run.Conclusion == "cancelled" {
		all, err := c.AllJobs(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		cancelled, err := cancelledJobs(ctx, c, all)
		if err != nil {
			return nil, err
		}
		if cancelled != "" {
			notes = append(notes, cancelled)
		}
	}
	result.Note = strings.Join(notes, "; ")

	outs, budget := extract.Extract(inputs, cfg)
	result.Budget = budget

	for k, o := range outs {
		j := &jobs[jobOf[k]]
		j.FailedSteps = append(j.FailedSteps, model.FailedStep{
			Number:       o.Number,
			Name:         o.Name,
			Excerpts:     o.Excerpts,
			OmittedLines: o.OmittedLines,
		})
	}

	// An annotation names its job and not its step, so it goes to the first failed
	// step.
	for ji, fj := range failedJobs {
		// Best-effort: most jobs have no annotation, and the excerpts stand without one.
		anns, _ := c.Annotations(ctx, fj.ID)
		if len(anns) > 0 && len(jobs[ji].FailedSteps) > 0 {
			jobs[ji].FailedSteps[0].Annotations = anns
		}
	}

	// The loop drops the errors of Annotations, so without this check a Ctrl-C during it
	// would end in a result and exit 0.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	result.Jobs = jobs
	return result, logErr
}

// stepInputs lists the failed steps of a job, without their logs. A job that failed
// outside a step (cancelled, infrastructure) gets one entry for the whole job.
func stepInputs(fj gh.FailedJob) []extract.StepInput {
	if len(fj.Steps) == 0 {
		return []extract.StepInput{{Number: 0, Name: "(job log)"}}
	}
	steps := make([]extract.StepInput, len(fj.Steps))
	for i, s := range fj.Steps {
		steps[i] = extract.StepInput{Number: s.Number, Name: s.Name}
	}
	return steps
}

// fillLogs gives each entry of stepInputs its log: the step's file in the archive, else
// the step's part of the job log. It never takes the log of another job. The note names
// the steps that did not get their own log.
func fillLogs(ctx context.Context, c ghAPI, archive logArchive, fj gh.FailedJob, steps []extract.StepInput) (note string, err error) {
	var noFile []int
	for i := range steps {
		ok := false
		if len(fj.Steps) > 0 && !fj.SharesLogName {
			steps[i].Log, ok = archive.StepLog(fj.Name, steps[i].Number)
		}
		if !ok {
			noFile = append(noFile, i)
		}
	}
	if len(noFile) == 0 {
		return "", nil
	}

	var jobLog string
	ok := false
	if !fj.SharesLogName {
		jobLog, ok = archive.JobLog(fj.Name)
	}
	if !ok {
		if jobLog, ok, err = c.JobLogByID(ctx, fj.ID); err != nil {
			return "", err
		}
	}
	if !ok {
		return fmt.Sprintf("job %q: no log excerpts: GitHub has no log of this job", fj.Name), nil
	}

	if len(fj.Steps) == 0 {
		steps[0].Log = jobLog
		return "", nil
	}
	var uncut []string
	for _, i := range noFile {
		if steps[i].Log, ok = cutStepLog(jobLog, fj.Steps[i].StartedAt, fj.Steps[i].CompletedAt); ok {
			continue
		}
		// The whole job log goes to the last failed step only, or a large log would be
		// repeated for every step.
		got := "no excerpts"
		if i == len(steps)-1 {
			steps[i].Log = jobLog
			got = "excerpts of the whole job log"
		}
		uncut = append(uncut, fmt.Sprintf("step %d %q has %s", steps[i].Number, steps[i].Name, got))
	}
	if len(uncut) == 0 {
		return "", nil
	}
	return fmt.Sprintf("job %q: its log could not be cut by the times of its steps: %s", fj.Name, strings.Join(uncut, ", ")), nil
}

// noArchive has no file of any job.
type noArchive struct{}

func (noArchive) JobLog(string) (string, bool)       { return "", false }
func (noArchive) StepLog(string, int) (string, bool) { return "", false }

// unfinishedNote says that the run goes on, which command waits for it, and how many of
// its jobs are still to finish. More jobs than that can be left: GitHub lists a job that
// waits for another through `needs` only after that one has finished (measured
// 2026-12-24 on glyph-livefire run 51541689490, whose list grew from 2 jobs to 3).
func unfinishedNote(ctx context.Context, c ghAPI, run model.Run, unfinished error) (string, error) {
	jobs, err := c.AllJobs(ctx, run.ID)
	if err != nil {
		return "", err
	}
	left := 0
	for _, j := range jobs {
		if j.Status != "completed" {
			left++
		}
	}
	verb := "have"
	if left == 1 {
		verb = "has"
	}
	return fmt.Sprintf("%s; the jobs here are those that have failed so far, and %d of the %d jobs listed so far %s not finished",
		oneLine(unfinished), left, len(jobs), verb), nil
}

// maxCancelledJobs bounds the note of a run whose whole matrix was cancelled. Each job
// it names costs a request for the reason.
const maxCancelledJobs = 10

// noFailingJobNote explains a red run none of whose jobs failed. Two causes are known.
// The workflow file did not parse, so the run has no job at all. Or jobs were cancelled
// (see cancelledJobs).
func noFailingJobNote(ctx context.Context, c ghAPI, run model.Run) (string, error) {
	jobs, err := c.AllJobs(ctx, run.ID)
	if err != nil {
		return "", err
	}
	ended := "failed"
	switch run.Conclusion {
	case "cancelled":
		ended = "was cancelled"
	case "timed_out":
		ended = "timed out"
	}
	if len(jobs) == 0 {
		cause := ""
		if ended == "failed" {
			cause = " — usually a workflow-file syntax error"
		}
		return fmt.Sprintf("this run %s without starting a job%s; open html_url for details", ended, cause), nil
	}
	cancelled, err := cancelledJobs(ctx, c, jobs)
	if err != nil {
		return "", err
	}
	if cancelled == "" {
		return fmt.Sprintf("this run %s with no failing job; open html_url for details", ended), nil
	}
	note := "no job of this run failed: " + cancelled
	// Not for a cancelled run: a person, a newer run or a time limit stopped it, and a
	// rerun can be useless or end the same way.
	if run.Conclusion == "failure" {
		note += fmt.Sprintf("; `gh run rerun %d --failed` runs the cancelled jobs again", run.ID)
	}
	return note, nil
}

// cancelledJobs names the cancelled jobs, each with GitHub's reason, and returns "" when
// there is none. A person, a newer run or the job's own time limit cancels a job, and so
// does GitHub when no hosted runner picks it up. GitHub gives the reason only in the
// job's annotations, and the first one of level failure holds it (measured 2026-12-23 on
// 40 cancelled jobs).
func cancelledJobs(ctx context.Context, c ghAPI, jobs []gh.JobResult) (string, error) {
	var cancelled []string
	var unread error
	more := 0
	for _, j := range jobs {
		if j.Conclusion != "cancelled" {
			continue
		}
		if len(cancelled) == maxCancelledJobs {
			more++
			continue
		}
		s := fmt.Sprintf("job %q was cancelled", j.Name)
		anns, err := c.Annotations(ctx, j.ID)
		if err != nil {
			unread = err
		}
		for _, a := range anns {
			if a.Level == "failure" {
				s += " (" + a.Message + ")"
				break
			}
		}
		cancelled = append(cancelled, s)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	list := strings.Join(cancelled, ", ")
	if more > 0 {
		list += fmt.Sprintf(", and %d more", more)
	}
	if unread != nil {
		list += "; not every reason could be read: " + oneLine(unread)
	}
	return list, nil
}

// oneLine is for a note, which is one line. An error can quote a response body.
func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }
