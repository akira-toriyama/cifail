package gh

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/akira-toriyama/cifail/internal/core"
)

// MissingChecks says what a commit lacks of the checks that a branch requires.
type MissingChecks struct {
	Base  string   // the branch that requires them
	Names []string // the required checks that nothing has reported on the commit
	// Unfinished names the checks of the commit that have not finished. One of Names can
	// still come after them.
	Unfinished []string
}

type apiBranch struct {
	Protection struct {
		RequiredStatusChecks struct {
			Contexts []string `json:"contexts"`
		} `json:"required_status_checks"`
	} `json:"protection"`
}

type apiRule struct {
	Parameters struct {
		RequiredStatusChecks []struct {
			Context string `json:"context"`
		} `json:"required_status_checks"`
	} `json:"parameters"`
}

// apiReported is a page of the check runs of a commit, or of its commit statuses.
type apiReported struct {
	TotalCount int `json:"total_count"`
	CheckRuns  []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"check_runs"`
	Statuses []struct {
		Context string `json:"context"`
		State   string `json:"state"`
	} `json:"statuses"`
}

// MissingChecks returns the checks that the base branch of pull request pr requires and
// that nothing has reported on the commit sha. A check that failed has reported.
//
// Names is empty too when there is nothing to say: the pull request is not open, so that
// nothing holds its merge any more, or the token may not read what is required or what
// was reported.
//
// A check counts by its name alone, as in prq. A rule can also name the app that has to
// report it.
func (c *Client) MissingChecks(ctx context.Context, pr int, sha string) (MissingChecks, error) {
	var p apiPull
	if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/pulls/%d", pr)), &p); err != nil {
		return MissingChecks{}, err
	}
	if p.State != "open" {
		return MissingChecks{}, nil
	}
	required, err := c.requiredChecks(ctx, p.Base.Ref)
	if err != nil || len(required) == 0 {
		return MissingChecks{}, err
	}
	seen, unfinished, err := c.reportedChecks(ctx, sha)
	if err != nil || seen == nil {
		return MissingChecks{}, err
	}
	m := MissingChecks{Base: p.Base.Ref, Unfinished: unfinished}
	for _, name := range required {
		if !seen[name] {
			seen[name] = true // branch protection and a ruleset can require the same check
			m.Names = append(m.Names, name)
		}
	}
	return m, nil
}

// requiredChecks returns what branch protection and the rulesets require of a branch, and
// leaves out the one of the two that the token may not read. The branch itself is asked,
// and not its protection: any reader of the repository gets an answer, and for the
// protection only an admin does.
func (c *Client) requiredChecks(ctx context.Context, branch string) ([]string, error) {
	var b apiBranch
	if _, err := c.getIfReadable(ctx, c.repoPath("/branches/"+escapeRef(branch)), &b); err != nil {
		return nil, err
	}
	var rules []apiRule
	if _, err := c.getIfReadable(ctx, c.repoPath("/rules/branches/"+escapeRef(branch)+"?per_page=100"), &rules); err != nil {
		return nil, err
	}
	names := b.Protection.RequiredStatusChecks.Contexts
	for _, r := range rules {
		for _, check := range r.Parameters.RequiredStatusChecks {
			names = append(names, check.Context)
		}
	}
	return names, nil
}

// reportedChecks returns the names of the check runs and the commit statuses of a commit,
// and those of them that have not finished. The names are nil when the token may not read
// them all: a check that looks absent may then have reported.
func (c *Client) reportedChecks(ctx context.Context, sha string) (names map[string]bool, unfinished []string, err error) {
	names = map[string]bool{}
	for _, kind := range []string{"check-runs", "status"} {
		seen := 0
		for page := 1; ; page++ {
			var list apiReported
			ok, err := c.getIfReadable(ctx, c.repoPath(fmt.Sprintf("/commits/%s/%s?per_page=100&page=%d", sha, kind, page)), &list)
			if err != nil || !ok {
				return nil, nil, err
			}
			for _, r := range list.CheckRuns {
				names[r.Name] = true
				if r.Status != "completed" {
					unfinished = append(unfinished, r.Name)
				}
			}
			for _, s := range list.Statuses {
				names[s.Context] = true
				if s.State == "pending" {
					unfinished = append(unfinished, s.Context)
				}
			}
			n := len(list.CheckRuns) + len(list.Statuses)
			seen += n
			if seen >= list.TotalCount || n == 0 {
				break
			}
		}
	}
	return names, unfinished, nil
}

// getIfReadable is getJSON for what the token may have no right to read, or what may not be
// there: it returns false, and no error, when GitHub answers 403 or 404. A rate limit has
// the status 403 too, and stays an error.
func (c *Client) getIfReadable(ctx context.Context, path string, v any) (bool, error) {
	status, err := c.getJSONStatus(ctx, path, v)
	if _, limited := errors.AsType[*core.RateLimitError](err); !limited && (status == http.StatusNotFound || status == http.StatusForbidden) {
		return false, nil
	}
	return err == nil, err
}
