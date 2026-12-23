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
	ResolveRun(ctx context.Context, t gh.Target) (model.Run, error)
	FailedJobs(ctx context.Context, runID int64) ([]gh.FailedJob, error)
	AllJobs(ctx context.Context, runID int64) ([]gh.JobResult, error)
	FetchLogs(ctx context.Context, runID int64) (logArchive, error)
	JobLogByID(ctx context.Context, jobID int64) (log string, ok bool, err error)
	Annotations(ctx context.Context, jobID int64) []model.Annotation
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

// Collect returns a core.CodeNoFailure error when the target has no failing run. A
// failed run without a failing job is a result: its Note says why. A run whose logs
// cannot be fetched is an error, because the logs are what the caller asked for.
func Collect(ctx context.Context, c *gh.Client, t gh.Target, cfg extract.Config) (*model.Result, error) {
	return collectFrom(ctx, ghAdapter{c}, t, cfg, false)
}

// CollectPartial is Collect for a caller that has a use for a run without its logs.
// When only the logs cannot be fetched, it returns a result next to the error: the
// failed jobs and steps with their annotations, the excerpts of the jobs whose log it
// has, and a Note with the reason. A rate limit gives no such result, because the
// annotations would take more requests.
func CollectPartial(ctx context.Context, c *gh.Client, t gh.Target, cfg extract.Config) (*model.Result, error) {
	return collectFrom(ctx, ghAdapter{c}, t, cfg, true)
}

func collectFrom(ctx context.Context, c ghAPI, t gh.Target, cfg extract.Config, partial bool) (*model.Result, error) {
	run, err := c.ResolveRun(ctx, t)
	if err != nil {
		return nil, err
	}

	failedJobs, err := c.FailedJobs(ctx, run.ID)
	if err != nil {
		return nil, err
	}

	result := &model.Result{Run: run, Budget: model.Budget{LimitBytes: cfg.BudgetBytes}}

	if len(failedJobs) == 0 {
		if result.Note, err = noFailingJobNote(ctx, c, run.ID); err != nil {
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
		// The message can quote a response body, and a note is one line.
		notes = append(notes, note+strings.Join(strings.Fields(err.Error()), " "))
		return nil
	}

	archive, err := c.FetchLogs(ctx, run.ID)
	fetched := err == nil
	if err != nil {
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
		anns := c.Annotations(ctx, fj.ID)
		if len(anns) > 0 && len(jobs[ji].FailedSteps) > 0 {
			jobs[ji].FailedSteps[0].Annotations = anns
		}
	}

	// Annotations swallows its errors, so without this check a Ctrl-C during the
	// loop would end in a result and exit 0.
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

// noFailingJobNote explains a run GitHub concluded as a failure although none of
// its jobs failed. Two causes are known: the workflow file did not parse, so the
// run has no job at all; or a hosted runner never picked a job up, which GitHub
// records as a cancelled job and gives the reason only in the job's annotation.
func noFailingJobNote(ctx context.Context, c ghAPI, runID int64) (string, error) {
	jobs, err := c.AllJobs(ctx, runID)
	if err != nil {
		return "", err
	}
	if len(jobs) == 0 {
		return "this run failed without starting a job — usually a workflow-file syntax error; open html_url for details", nil
	}
	var cancelled []string
	for _, j := range jobs {
		if j.Conclusion != "cancelled" {
			continue
		}
		s := fmt.Sprintf("job %q was cancelled", j.Name)
		for _, a := range c.Annotations(ctx, j.ID) {
			if a.Level == "failure" {
				s += " (" + a.Message + ")"
				break
			}
		}
		cancelled = append(cancelled, s)
	}
	// Annotations swallows its errors, an interrupt included.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(cancelled) == 0 {
		return "this run failed with no failing job; open html_url for details", nil
	}
	return fmt.Sprintf("no job of this run failed: %s; `gh run rerun %d --failed` runs the cancelled jobs again",
		strings.Join(cancelled, ", "), runID), nil
}
