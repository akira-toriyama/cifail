package gh

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// LastGreenRun returns the newest green run created before the given time. It returns
// false when there is none, which is not an error: delta still produces a report. The
// server does all the filtering, so no page limit can hide an older green run.
func (c *Client) LastGreenRun(ctx context.Context, workflowID int64, branch string, before time.Time) (RunSummary, bool, error) {
	v := url.Values{
		"branch":   {branch},
		"status":   {"success"},
		"created":  {"<" + before.UTC().Format(time.RFC3339)},
		"per_page": {"1"},
	}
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
