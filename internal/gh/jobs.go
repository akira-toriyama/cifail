package gh

import (
	"context"
	"fmt"
	"time"

	"github.com/akira-toriyama/cifail/internal/model"
)

type apiStep struct {
	Number      int       `json:"number"`
	Name        string    `json:"name"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

type apiJob struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HTMLURL    string    `json:"html_url"`
	Steps      []apiStep `json:"steps"`
}

type apiJobList struct {
	TotalCount int      `json:"total_count"`
	Jobs       []apiJob `json:"jobs"`
}

type FailedJob struct {
	ID          int64
	Name        string
	Conclusion  string
	HTMLURL     string
	Annotations []model.Annotation
	Steps       []FailedStep
	// SharesLogName is set when another job of the run has the same name in the log
	// archive, so that the name does not tell whose file it is.
	SharesLogName bool
}

// FailedStep has the times GitHub gives in whole seconds. A time it does not give is
// zero.
type FailedStep struct {
	Number      int
	Name        string
	StartedAt   time.Time
	CompletedAt time.Time
}

// JobResult, unlike FailedJob, exists for passing jobs too. A job of the same name that
// passed on the same sha is what `flake` looks for.
type JobResult struct {
	ID   int64
	Name string
	// Status is completed for a job that has a Conclusion.
	Status     string
	Conclusion string
	HTMLURL    string
}

// AllJobs lists the jobs of the latest attempt.
func (c *Client) AllJobs(ctx context.Context, runID int64) ([]JobResult, error) {
	return c.listJobs(ctx, fmt.Sprintf("/actions/runs/%d/jobs", runID))
}

// AttemptJobs returns nil on any error: GitHub answers 404 for an attempt it does not
// have, and the verdict stands without it.
func (c *Client) AttemptJobs(ctx context.Context, runID int64, attempt int) []JobResult {
	jobs, err := c.listJobs(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs", runID, attempt))
	if err != nil {
		return nil
	}
	return jobs
}

func (c *Client) fetchAllJobs(ctx context.Context, endpoint string) ([]apiJob, error) {
	var jobs []apiJob
	page := 1
	for {
		var list apiJobList
		path := c.repoPath(fmt.Sprintf("%s?per_page=100&page=%d", endpoint, page))
		if err := c.getJSON(ctx, path, &list); err != nil {
			return nil, err
		}
		jobs = append(jobs, list.Jobs...)
		if len(jobs) >= list.TotalCount || len(list.Jobs) == 0 {
			break
		}
		page++
	}
	return jobs, nil
}

func (c *Client) listJobs(ctx context.Context, endpoint string) ([]JobResult, error) {
	jobs, err := c.fetchAllJobs(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	out := make([]JobResult, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, JobResult{ID: j.ID, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion, HTMLURL: j.HTMLURL})
	}
	return out, nil
}

// FailedJobs returns the jobs that failed or timed out. One without such a step has no
// Steps, so that the caller can fall back to the whole job log.
func (c *Client) FailedJobs(ctx context.Context, runID int64) ([]FailedJob, error) {
	jobs, err := c.fetchAllJobs(ctx, fmt.Sprintf("/actions/runs/%d/jobs", runID))
	if err != nil {
		return nil, err
	}

	sameLogName := map[string]int{}
	for _, j := range jobs {
		sameLogName[logName(j.Name)]++
	}
	var out []FailedJob
	for _, j := range jobs {
		if !failed(j.Conclusion) {
			continue
		}
		fj := FailedJob{ID: j.ID, Name: j.Name, Conclusion: j.Conclusion, HTMLURL: j.HTMLURL,
			SharesLogName: sameLogName[logName(j.Name)] > 1}
		for _, s := range j.Steps {
			if failed(s.Conclusion) {
				fj.Steps = append(fj.Steps, FailedStep{Number: s.Number, Name: s.Name,
					StartedAt: s.StartedAt, CompletedAt: s.CompletedAt})
			}
		}
		out = append(out, fj)
	}
	return out, nil
}

func failed(conclusion string) bool { return conclusion == "failure" || conclusion == "timed_out" }
