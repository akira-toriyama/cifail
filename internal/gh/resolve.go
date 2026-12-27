package gh

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/current"
	"github.com/akira-toriyama/cifail/internal/model"
)

// Target uses the first of RunID, PR and Branch that is set. A zero Target is a usage
// error.
type Target struct {
	RunID  int64
	PR     int
	Branch string
}

type apiRun struct {
	ID           int64     `json:"id"`
	WorkflowID   int64     `json:"workflow_id"`
	CheckSuiteID int64     `json:"check_suite_id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Event        string    `json:"event"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	RunAttempt   int       `json:"run_attempt"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	// HeadRepository is empty when the fork the run came from was deleted.
	HeadRepository struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

type apiRunList struct {
	TotalCount int      `json:"total_count"`
	Runs       []apiRun `json:"workflow_runs"`
}

type apiPull struct {
	State string `json:"state"`
	Head  struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
		// Repo is nil when the fork the pull request came from was deleted.
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

// ResolveRun returns the target's newest run that concluded `failure`, and a
// core.CodeNoFailure error when there is none. For PR and for Branch that is not the
// same question: see countedFailure and latestFailure.
func (c *Client) ResolveRun(ctx context.Context, t Target) (model.Run, error) {
	return c.resolveRun(ctx, t, "failure")
}

// ResolveRedRun is ResolveRun, except that RunID may also name a run that was
// cancelled, timed out or never started. It is for a caller that explains one run:
// `flake` and `delta` look for a failed job to compare, and such a run can have none.
func (c *Client) ResolveRedRun(ctx context.Context, t Target) (model.Run, error) {
	return c.resolveRun(ctx, t, redConclusions...)
}

// redConclusions are the conclusions that `cifail --run` explains.
var redConclusions = []string{"failure", "cancelled", "timed_out", "startup_failure"}

// resolveRun takes a run named by RunID when it concluded one of accepted. A run it turns
// down comes next to the soft miss: a core.UnfinishedRunError for one that has not
// finished. PR and Branch always look for `failure`.
func (c *Client) resolveRun(ctx context.Context, t Target, accepted ...string) (model.Run, error) {
	switch {
	case t.RunID != 0:
		var r apiRun
		if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/actions/runs/%d", t.RunID)), &r); err != nil {
			return model.Run{}, err
		}
		if r.Status != "completed" {
			return toRun(r), &core.UnfinishedRunError{
				Err: core.NoFailuref("run %d has not finished (status=%q): `cifail wait --run %d -R %s/%s` waits for it and prints the verdict",
					t.RunID, r.Status, t.RunID, c.Owner, c.Repo)}
		}
		if !slices.Contains(accepted, r.Conclusion) {
			return toRun(r), core.NoFailuref("run %d did not fail (conclusion=%q)", t.RunID, r.Conclusion)
		}
		return toRun(r), nil

	case t.PR != 0:
		return c.countedFailure(ctx, t.PR)

	case t.Branch != "":
		return c.latestFailure(ctx, t.Branch)

	default:
		return model.Run{}, core.Usagef("no target: pass --run, --pr, or --branch (or run inside a repo checkout)")
	}
}

// PullHeadSHA asks the branch of an open pull request for its tip, because the head.sha of
// the pull request lags a push: it named the commit before for 0.6 to 1.3 seconds after 13
// of 13 pushes, while the branch named the new commit at once (cifail#94, 2026-12-24). The
// branch of a closed pull request says nothing about it: it can move on or be deleted.
func (c *Client) PullHeadSHA(ctx context.Context, pr int) (string, error) {
	var p apiPull
	if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/pulls/%d", pr)), &p); err != nil {
		return "", err
	}
	if p.Head.SHA == "" {
		return "", core.APIf("PR #%d has no head SHA", pr)
	}
	if p.State != "open" || p.Head.Repo == nil {
		return p.Head.SHA, nil
	}
	var branch struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	status, err := c.getJSONStatus(ctx, "/repos/"+p.Head.Repo.FullName+"/git/ref/heads/"+escapeRef(p.Head.Ref), &branch)
	if err != nil {
		_, limited := errors.AsType[*core.RateLimitError](err)
		if !limited && (status == http.StatusNotFound || status == http.StatusForbidden) {
			// The branch was deleted, or the token cannot read the fork.
			return p.Head.SHA, nil
		}
		return "", err
	}
	if branch.Object.SHA == "" {
		return "", core.APIf("branch %q of PR #%d has no sha", p.Head.Ref, pr)
	}
	return branch.Object.SHA, nil
}

// escapeRef escapes each segment of a ref and keeps its slashes, which the API reads as
// part of the path.
func escapeRef(ref string) string {
	segs := strings.Split(ref, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

// ResolveCommit accepts whatever the commits API does (a short sha, a branch, a tag).
// A ref GitHub does not know is bad input and not an API failure: it answers 422 for
// an unknown or ambiguous sha and 404 for an unknown branch.
func (c *Client) ResolveCommit(ctx context.Context, ref string) (string, error) {
	var commit struct {
		SHA string `json:"sha"`
	}
	status, err := c.getJSONStatus(ctx, c.repoPath("/commits/"+escapeRef(ref)), &commit)
	if status == http.StatusNotFound || status == http.StatusUnprocessableEntity {
		return "", core.Usagef("%q does not name a commit in %s/%s", ref, c.Owner, c.Repo)
	}
	if err != nil {
		return "", err
	}
	if commit.SHA == "" {
		return "", core.APIf("commit %q has no sha", ref)
	}
	return commit.SHA, nil
}

// countedFailure returns the newest failed run on the head commit of a pull request, out
// of the runs that `wait` judges the commit by. A failed run that a newer run replaced is
// no answer: GitHub, prq and `wait` can all call the pull request green next to it. The
// list is not filtered by status, because a list of failures does not show the newer run.
func (c *Client) countedFailure(ctx context.Context, pr int) (model.Run, error) {
	sha, err := c.PullHeadSHA(ctx, pr)
	if err != nil {
		return model.Run{}, err
	}
	runs, err := c.runsForSHA(ctx, sha)
	if err != nil {
		return model.Run{}, err
	}
	counted := current.Of(runs, func(r apiRun) current.Run {
		return current.Run{ID: r.ID, WorkflowID: r.WorkflowID, Event: r.Event}
	})
	if i := slices.IndexFunc(counted, runFailed); i >= 0 {
		return toRun(counted[i]), nil
	}
	return model.Run{}, c.noCountedFailure(pr, runs, counted)
}

// noCountedFailure is the soft miss for a pull request without a failed run that counts.
// It names the commands that go further: such a pull request can have runs that have not
// finished, and `wait` calls it red for a run that was cancelled or timed out.
func (c *Client) noCountedFailure(pr int, runs, counted []apiRun) *core.Error {
	var facts []string
	if i := slices.IndexFunc(runs, runFailed); i >= 0 {
		// The run does not count, so a run that counts has replaced it.
		newer := counted[slices.IndexFunc(counted, func(r apiRun) bool {
			return r.WorkflowID == runs[i].WorkflowID && r.Event == runs[i].Event
		})]
		state := fmt.Sprintf("conclusion=%q", newer.Conclusion)
		if newer.Status != "completed" {
			state = fmt.Sprintf("status=%q", newer.Status)
		}
		facts = append(facts, fmt.Sprintf("run %d failed, but a newer run of the same workflow and event replaced it: run %d (%s)",
			runs[i].ID, newer.ID, state))
	}
	unfinished := false
	for _, r := range counted {
		switch {
		case r.Status != "completed":
			unfinished = true
		case slices.Contains(redConclusions, r.Conclusion):
			facts = append(facts, fmt.Sprintf("`cifail --run %d -R %s/%s` prints why run %d concluded %s",
				r.ID, c.Owner, c.Repo, r.ID, r.Conclusion))
		}
	}
	if unfinished {
		facts = append(facts, fmt.Sprintf("not all runs have finished: `cifail wait --pr %d -R %s/%s` waits for the rest and prints the verdict",
			pr, c.Owner, c.Repo))
	}
	msg := fmt.Sprintf("no failing run found for PR #%d", pr)
	if len(facts) > 0 {
		msg += ": " + strings.Join(facts, "; ")
	}
	return core.NoFailuref("%s", msg)
}

// latestFailure returns the newest failed run in the history of a branch, whatever ran
// after it on the same commit or a later one. It keeps a run that countedFailure leaves
// out: without it the answer would be an older failure, and not that there is none. The
// server filters by status, so that newer runs that did not fail cannot fill the page and
// hide the failure.
func (c *Client) latestFailure(ctx context.Context, branch string) (model.Run, error) {
	v := url.Values{"branch": {branch}, "status": {"failure"}, "per_page": {"30"}}
	var list apiRunList
	if err := c.getJSON(ctx, c.repoPath("/actions/runs?"+v.Encode()), &list); err != nil {
		return model.Run{}, err
	}
	// The API returns the newest run first.
	if i := slices.IndexFunc(list.Runs, runFailed); i >= 0 {
		return toRun(list.Runs[i]), nil
	}
	return model.Run{}, core.NoFailuref("no failing run found for branch %q", branch)
}

func runFailed(r apiRun) bool { return r.Status == "completed" && r.Conclusion == "failure" }

func toRun(r apiRun) model.Run {
	return model.Run{
		ID:         r.ID,
		WorkflowID: r.WorkflowID,
		Name:       r.Name,
		Status:     r.Status,
		Conclusion: r.Conclusion,
		Event:      r.Event,
		HeadBranch: r.HeadBranch,
		HeadSHA:    r.HeadSHA,
		Attempt:    r.RunAttempt,
		HTMLURL:    r.HTMLURL,
		CreatedAt:  r.CreatedAt,
	}
}

func toRunSummary(r apiRun) RunSummary {
	return RunSummary{
		ID:           r.ID,
		WorkflowID:   r.WorkflowID,
		CheckSuiteID: r.CheckSuiteID,
		Name:         r.Name,
		Status:       r.Status,
		Conclusion:   r.Conclusion,
		Event:        r.Event,
		HTMLURL:      r.HTMLURL,
		StartedAt:    r.RunStartedAt,
		HeadSHA:      r.HeadSHA,
		HeadBranch:   r.HeadBranch,
		HeadRepo:     r.HeadRepository.FullName,
	}
}
