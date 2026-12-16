package gh

import (
	"context"
	"fmt"
	"net/url"
)

// LastGreenRun returns false when the branch has no green run, which is not an error:
// delta still produces a report. The server filters by workflow, branch and status, so
// no page limit can hide an older green run.
func (c *Client) LastGreenRun(ctx context.Context, workflowID int64, branch string) (RunSummary, bool, error) {
	v := url.Values{"branch": {branch}, "status": {"success"}, "per_page": {"1"}}
	var list apiRunList
	path := c.repoPath(fmt.Sprintf("/actions/workflows/%d/runs?%s", workflowID, v.Encode()))
	if err := c.getJSON(ctx, path, &list); err != nil {
		return RunSummary{}, false, err
	}
	if len(list.Runs) == 0 {
		return RunSummary{}, false, nil
	}
	return toRunSummary(list.Runs[0]), true, nil
}
