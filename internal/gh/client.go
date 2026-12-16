// Package gh talks to the GitHub REST API for cifail: it reuses the user's `gh`
// CLI token (no separate auth or per-repo config), resolves a PR/branch/run to
// its latest failing workflow run, and downloads the run log archive once to
// pull out the failed steps. It returns raw data (run metadata, failed jobs and
// steps, per-step log text, annotations); the extract package does the paring.
package gh

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

const (
	apiBase     = "https://api.github.com"
	apiVersion  = "2022-11-28"
	userAgent   = "cifail"
	httpTimeout = 30 * time.Second
)

// Client is an authenticated GitHub API client scoped to one repository.
type Client struct {
	Owner string
	Repo  string
	token string
	http  *http.Client
	base  string
}

// NewClient builds a client for owner/repo, reusing the `gh` CLI's token. The
// token is fetched via `gh auth token` (cancellable via ctx), so cifail needs no
// auth of its own.
func NewClient(ctx context.Context, owner, repo string) (*Client, error) {
	token, err := ghAuthToken(ctx)
	if err != nil {
		return nil, err
	}
	return &Client{
		Owner: owner,
		Repo:  repo,
		token: token,
		http:  &http.Client{Timeout: httpTimeout},
		base:  apiBase,
	}, nil
}

// ghAuthToken shells out to `gh auth token` to reuse the user's existing
// GitHub authentication. exec.CommandContext ties the child to ctx so a Ctrl-C
// kills it instead of orphaning it.
func ghAuthToken(ctx context.Context) (string, error) {
	// #nosec G204 -- fixed argv (`gh auth token`); no user input reaches the argv.
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", core.APIf("could not get a GitHub token from `gh auth token` (is the gh CLI installed and authenticated? run `gh auth login`): %v", err)
	}
	token := strings.TrimSpace(string(out))
	if token == "" {
		return "", core.APIf("`gh auth token` returned an empty token; run `gh auth login`")
	}
	return token, nil
}

// newRequest builds an authenticated GET for an API path (absolute, starting
// with "/") or a full URL, bound to ctx so the request is cancellable.
func (c *Client) newRequest(ctx context.Context, pathOrURL string) (*http.Request, error) {
	url := pathOrURL
	if strings.HasPrefix(pathOrURL, "/") {
		url = c.base + pathOrURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, core.APIf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	return req, nil
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	_, err := c.getJSONStatus(ctx, path, v)
	return err
}

// getJSONStatus is getJSON that also returns the HTTP status (0 when no
// response arrived), for a caller that reads one status as the user's input
// error instead of an API failure.
func (c *Client) getJSONStatus(ctx context.Context, path string, v any) (int, error) {
	req, err := c.newRequest(ctx, path)
	if err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, core.APIf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, c.statusError(path, resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return resp.StatusCode, core.APIf("decode %s: %v", path, err)
	}
	return resp.StatusCode, nil
}

// getRaw GETs a path (following redirects, e.g. the log archive's signed URL)
// and returns the raw body bytes.
func (c *Client) getRaw(ctx context.Context, path string) ([]byte, error) {
	req, err := c.newRequest(ctx, path)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, core.APIf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, c.statusError(path, resp)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, core.APIf("read %s: %v", path, err)
	}
	return b, nil
}

// statusError turns a non-200 response into a typed error, mapping auth/rate
// problems to actionable messages.
func (c *Client) statusError(path string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	msg := strings.TrimSpace(string(body))
	if reset, limited := rateLimitReset(resp, msg, time.Now()); limited {
		return &core.RateLimitError{ResetAt: reset,
			Err: core.APIf("GitHub rate limit exceeded (GET %s); it resets at %s", path, reset.UTC().Format(time.RFC3339))}
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return core.APIf("GitHub denied GET %s (%d) — token may lack access to %s/%s: %s", path, resp.StatusCode, c.Owner, c.Repo, msg)
	case http.StatusNotFound:
		return core.APIf("not found: GET %s (%d)", path, resp.StatusCode)
	default:
		return core.APIf("GitHub GET %s failed (%d): %s", path, resp.StatusCode, msg)
	}
}

// rateLimitReset reports whether resp refuses the request for a rate limit and,
// if so, when GitHub accepts requests again. The hourly quota and the secondary
// limits share the 403 and 429 statuses with other refusals, so the headers and
// the message decide. The order of the headers and the minute without one follow
// GitHub's "Rate limits for the REST API", "Exceeding the rate limit".
func rateLimitReset(resp *http.Response, msg string, now time.Time) (time.Time, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		return now.Add(time.Duration(s) * time.Second), true
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if s, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return time.Unix(s, 0), true
		}
		return now.Add(time.Minute), true
	}
	if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(msg), "secondary rate limit") {
		return now.Add(time.Minute), true
	}
	return time.Time{}, false
}

func (c *Client) repoPath(suffix string) string {
	return fmt.Sprintf("/repos/%s/%s%s", c.Owner, c.Repo, suffix)
}
