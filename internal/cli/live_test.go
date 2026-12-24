//go:build live

package cli

// TestLive runs one cifail command against GitHub itself and logs each request with the
// seconds since the start and GitHub's answer. It can start a run again right before a
// chosen request, to measure a rerun that races `cifail wait`. The answers of a scripted
// GitHub for such a race have to be measured first: right after a rerun, GitHub listed no
// job and still served the log of the attempt before (glyph-livefire#274, 2026-12-24).
// CI does not run it, because it starts runs on GitHub.
//
//	LIVE_ARGS    the arguments of cifail, separated by spaces
//	LIVE_BEFORE  a regexp: the run is started again right before the LIVE_NTH request
//	             whose URL path matches it (not set: no run is started again)
//	LIVE_NTH     which matching request (default 1)
//	LIVE_REPO    owner/repo of the run to start again
//	LIVE_RERUN   the id of the run to start again
//
// How to measure a race:
//
//  1. Open a pull request in akira-toriyama/glyph-livefire, from a branch
//     wo/<topic>-probe, that adds a workflow whose run ends red. It is never merged.
//     glyph-livefire#274 has two such workflows: one fails in every attempt, the other
//     only in the odd ones.
//  2. When the run is red, call TestLive without LIVE_BEFORE. The log shows the requests
//     of the command in their order, for LIVE_BEFORE and LIVE_NTH to pick from.
//  3. Call it with the rerun, here before the first request for the jobs of the run:
//
//     LIVE_ARGS='wait -R akira-toriyama/glyph-livefire --run <id>' \
//     LIVE_REPO=akira-toriyama/glyph-livefire LIVE_RERUN=<id> LIVE_BEFORE='/jobs$' \
//     go test -tags live -run '^TestLive$' -count=1 -v -timeout 20m ./internal/cli
//
//  4. Clean up: cancel the runs that have not finished, close the pull request, and
//     delete its branch.
//
// Without -count=1, go test can answer a repeated call from its cache. Without -v, it
// does not print the log of a call that passes. Its default timeout of 10 minutes is
// short for `cifail wait`, which can wait 9 minutes, or longer with --max-block.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

const liveAPIHost = "api.github.com"

type liveTransport struct {
	t     *testing.T
	base  http.RoundTripper
	start time.Time

	before *regexp.Regexp // nil: no run is started again
	nth    int
	seen   int
	repo   string
	rerun  string
	token  string
}

func (l *liveTransport) logf(format string, args ...any) {
	l.t.Logf("%6.2fs  %s", time.Since(l.start).Seconds(), fmt.Sprintf(format, args...))
}

func (l *liveTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	where := req.URL.Path
	if req.URL.Host != liveAPIHost {
		// A log is served from a signed URL, which opens it to anyone who has the URL.
		where = req.URL.Host
	}
	if l.before != nil && l.before.MatchString(req.URL.Path) {
		l.seen++
		if l.seen == l.nth {
			l.startAgain(req.Context())
		}
	}
	resp, err := l.base.RoundTrip(req)
	if err != nil {
		l.logf("%s %s: %v", req.Method, where, err)
		return nil, err
	}
	summary := ""
	if req.URL.Host == liveAPIHost && resp.StatusCode == http.StatusOK {
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			l.logf("%s %s: %d, then %v", req.Method, where, resp.StatusCode, err)
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(b))
		summary = liveSummary(req.URL.Path, b)
	}
	l.logf("%s %s: %d %s", req.Method, where, resp.StatusCode, summary)
	return resp, nil
}

func (l *liveTransport) startAgain(ctx context.Context) {
	url := "https://" + liveAPIHost + "/repos/" + l.repo + "/actions/runs/" + l.rerun + "/rerun"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		l.t.Errorf("start run %s again: %v", l.rerun, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := l.base.RoundTrip(req)
	if err != nil {
		l.t.Errorf("start run %s again: %v", l.rerun, err)
		return
	}
	defer resp.Body.Close()
	l.logf(">>> POST %s: %d", req.URL.Path, resp.StatusCode)
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		l.t.Errorf("GitHub did not start run %s again: %s", l.rerun, b)
	}
}

type liveRun struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
}

func (r liveRun) String() string {
	return fmt.Sprintf("{%d %s %s/%s attempt=%d started=%s}", r.ID, r.Name, r.Status, r.Conclusion, r.RunAttempt, r.RunStartedAt)
}

type liveJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunAttempt int    `json:"run_attempt"`
}

func (j liveJob) String() string {
	return fmt.Sprintf("{%d %s %s/%s attempt=%d}", j.ID, j.Name, j.Status, j.Conclusion, j.RunAttempt)
}

var (
	liveRunRe  = regexp.MustCompile(`/actions/runs/\d+$`)
	liveRunsRe = regexp.MustCompile(`/actions/runs$`)
	liveJobsRe = regexp.MustCompile(`/actions/runs/\d+/jobs$`)
)

// liveSummary is the part of an answer that a rerun changes.
func liveSummary(path string, b []byte) string {
	switch {
	case liveRunRe.MatchString(path):
		var r liveRun
		_ = json.Unmarshal(b, &r)
		return r.String()
	case liveRunsRe.MatchString(path):
		var list struct {
			Runs []liveRun `json:"workflow_runs"`
		}
		_ = json.Unmarshal(b, &list)
		return fmt.Sprint(list.Runs)
	case liveJobsRe.MatchString(path):
		var list struct {
			Jobs []liveJob `json:"jobs"`
		}
		_ = json.Unmarshal(b, &list)
		return fmt.Sprint(list.Jobs)
	}
	return ""
}

func TestLive(t *testing.T) {
	args := strings.Fields(os.Getenv("LIVE_ARGS"))
	if len(args) == 0 {
		t.Skip("LIVE_ARGS is not set")
	}
	tr := &liveTransport{t: t, base: http.DefaultTransport, nth: 1,
		repo: os.Getenv("LIVE_REPO"), rerun: os.Getenv("LIVE_RERUN")}
	if expr := os.Getenv("LIVE_BEFORE"); expr != "" {
		if tr.repo == "" || tr.rerun == "" {
			t.Fatal("LIVE_BEFORE needs LIVE_REPO and LIVE_RERUN, the run to start again")
		}
		var err error
		if tr.before, err = regexp.Compile(expr); err != nil {
			t.Fatalf("LIVE_BEFORE: %v", err)
		}
		if s := os.Getenv("LIVE_NTH"); s != "" {
			if tr.nth, err = strconv.Atoi(s); err != nil || tr.nth < 1 {
				t.Fatalf("LIVE_NTH = %q, want a number from 1", s)
			}
		}
		token, err := exec.Command("gh", "auth", "token").Output()
		if err != nil {
			t.Fatalf("gh auth token: %v", err)
		}
		tr.token = strings.TrimSpace(string(token))
	}

	var stdout bytes.Buffer
	oldOut, oldTransport := out, http.DefaultTransport
	out, http.DefaultTransport = &stdout, tr
	t.Cleanup(func() { out, http.DefaultTransport = oldOut, oldTransport })

	cmd := newRootCmd()
	t.Cleanup(func() { newRootCmd() })
	cmd.SetArgs(args)
	tr.start = time.Now()
	err := cmd.ExecuteContext(context.Background())
	tr.logf("exit=%d err=%v\nstdout:\n%s", core.ExitCode(err), err, stdout.String())
	if tr.before != nil && tr.seen < tr.nth {
		t.Errorf("run %s was not started again: %d of the requests matched LIVE_BEFORE, and LIVE_NTH is %d", tr.rerun, tr.seen, tr.nth)
	}
}
