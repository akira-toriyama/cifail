package gh

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

type RunSummary struct {
	ID int64
	// WorkflowID is what `flake` matches siblings by, because two workflows can
	// share a name.
	WorkflowID int64
	// CheckSuiteID is the check suite the run reports into: one suite per run.
	// `wait` matches it against the commit's suites to find a run the run list
	// does not show.
	CheckSuiteID int64
	Name         string
	Status       string // queued | in_progress | completed
	Conclusion   string
	Event        string
	HTMLURL      string
	StartedAt    time.Time
	HeadSHA      string
	HeadBranch   string
	HeadRepo     string // owner/repo that HeadBranch is a branch of: a fork, for its pull request
}

// BranchRuns returns true when the branch has more runs than perPage, so that a cut
// survey does not pass for a full one.
func (c *Client) BranchRuns(ctx context.Context, branch string, perPage int) ([]RunSummary, bool, error) {
	v := url.Values{"branch": {branch}, "per_page": {fmt.Sprint(perPage)}}
	var list apiRunList
	if err := c.getJSON(ctx, c.repoPath("/actions/runs?"+v.Encode()), &list); err != nil {
		return nil, false, err
	}
	out := make([]RunSummary, 0, len(list.Runs))
	for _, r := range list.Runs {
		out = append(out, toRunSummary(r))
	}
	return out, list.TotalCount > len(out), nil
}

func (c *Client) RunsForSHA(ctx context.Context, sha string) ([]RunSummary, error) {
	runs, err := c.runsForSHA(ctx, sha)
	if err != nil {
		return nil, err
	}
	var out []RunSummary
	for _, r := range runs {
		out = append(out, toRunSummary(r))
	}
	return out, nil
}

// runsForSHA returns every run of the commit, the newest first, as the API does.
func (c *Client) runsForSHA(ctx context.Context, sha string) ([]apiRun, error) {
	var out []apiRun
	page := 1
	for {
		v := url.Values{"head_sha": {sha}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		var list apiRunList
		if err := c.getJSON(ctx, c.repoPath("/actions/runs?"+v.Encode()), &list); err != nil {
			return nil, err
		}
		out = append(out, list.Runs...)
		if len(out) >= list.TotalCount || len(list.Runs) == 0 {
			break
		}
		page++
	}
	return out, nil
}

// NewerRun returns the newest run that the event of run r started of its workflow on its
// branch, and false when no run is newer than r. Newest is by run id, as in
// internal/current: a re-run keeps its id. Two forks can each have a branch of the same
// name, and the API's branch filter does not tell them apart.
func (c *Client) NewerRun(ctx context.Context, r RunSummary) (RunSummary, bool, error) {
	if r.WorkflowID == 0 || r.HeadBranch == "" {
		return RunSummary{}, false, nil // an empty branch filter would match every branch
	}
	v := url.Values{"branch": {r.HeadBranch}, "event": {r.Event}, "per_page": {"30"}}
	var list apiRunList
	if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/actions/workflows/%d/runs?%s", r.WorkflowID, v.Encode())), &list); err != nil {
		return RunSummary{}, false, err
	}
	newest := r
	for _, other := range list.Runs {
		if other.ID > newest.ID && other.HeadRepository.FullName == r.HeadRepo {
			newest = toRunSummary(other)
		}
	}
	return newest, newest.ID != r.ID, nil
}

// Run returns one workflow run's status snapshot by id. `wait --run` polls it:
// a run id is the only handle that tells a workflow_dispatch run or a rerun
// apart from the other runs of the same head sha.
func (c *Client) Run(ctx context.Context, runID int64) (RunSummary, error) {
	var r apiRun
	if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/actions/runs/%d", runID)), &r); err != nil {
		return RunSummary{}, err
	}
	return toRunSummary(r), nil
}
