package gh

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

// actionsApp is the slug of the GitHub App that owns workflow runs. Other apps
// open check suites on a commit too, and one that never reports stays queued
// for good, so only this app's suites say anything about workflow runs.
const actionsApp = "github-actions"

// SuiteSummary is one GitHub Actions check suite of a commit. Every workflow
// run reports into exactly one, so a suite no listed run belongs to is a run
// the run list does not show.
type SuiteSummary struct {
	ID         int64
	Status     string // queued | in_progress | completed (and requested | waiting | pending)
	Conclusion string
	CreatedAt  time.Time
	HTMLURL    string // the commit's checks page, opened on this suite
}

type apiSuiteList struct {
	TotalCount int `json:"total_count"`
	Suites     []struct {
		ID         int64     `json:"id"`
		Status     string    `json:"status"`
		Conclusion string    `json:"conclusion"`
		CreatedAt  time.Time `json:"created_at"`
		App        struct {
			Slug string `json:"slug"`
		} `json:"app"`
	} `json:"check_suites"`
}

// ActionsSuites lists the GitHub Actions check suites of a commit, paginating.
// The commit's check suites are read from the commit itself, where the run list
// filtered by head_sha is a search: a run can exist, and block a merge, before
// that search returns it. GitHub answers 422 for a sha it does not hold, which
// is the caller's input error (exit 2): the commit was not pushed, or belongs to
// another repository.
func (c *Client) ActionsSuites(ctx context.Context, sha string) ([]SuiteSummary, error) {
	var out []SuiteSummary
	seen := 0
	for page := 1; ; page++ {
		v := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}}
		var list apiSuiteList
		status, err := c.getJSONStatus(ctx, c.repoPath("/commits/"+sha+"/check-suites?"+v.Encode()), &list)
		if status == http.StatusUnprocessableEntity {
			return nil, core.Usagef("commit %s is not in %s/%s on GitHub: push it, or name its repository with --repo", sha, c.Owner, c.Repo)
		}
		if err != nil {
			return nil, err
		}
		for _, s := range list.Suites {
			if s.App.Slug != actionsApp {
				continue
			}
			out = append(out, SuiteSummary{
				ID: s.ID, Status: s.Status, Conclusion: s.Conclusion, CreatedAt: s.CreatedAt,
				HTMLURL: fmt.Sprintf("https://github.com/%s/%s/commit/%s/checks?check_suite_id=%d", c.Owner, c.Repo, sha, s.ID),
			})
		}
		seen += len(list.Suites)
		if seen >= list.TotalCount || len(list.Suites) == 0 {
			return out, nil
		}
	}
}
