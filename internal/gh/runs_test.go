package gh

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
)

func TestRunsForSHA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("head_sha"); got != "deadbeef" {
			t.Errorf("head_sha = %q, want deadbeef", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":2,"workflow_runs":[
			{"id":1,"name":"ci","status":"completed","conclusion":"failure","event":"push","html_url":"h1","run_started_at":"2026-07-03T00:00:00Z"},
			{"id":2,"name":"lint","status":"in_progress","conclusion":null,"run_started_at":"2026-07-03T00:00:05Z"}]}`)
	}))
	defer srv.Close()

	c := &Client{Owner: "o", Repo: "r", token: "t", http: srv.Client(), base: srv.URL}
	runs, err := c.RunsForSHA(context.Background(), "deadbeef")
	if err != nil {
		t.Fatalf("RunsForSHA: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	if runs[0].Conclusion != "failure" || runs[1].Status != "in_progress" {
		t.Errorf("unexpected runs: %+v", runs)
	}
	if runs[0].StartedAt.IsZero() {
		t.Errorf("run_started_at not parsed for run 0")
	}
}

func TestCurrentSHA(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init")
	git("commit", "--allow-empty", "-m", "x")

	sha, err := CurrentSHA(context.Background(), dir)
	if err != nil {
		t.Fatalf("CurrentSHA: %v", err)
	}
	if len(sha) < 7 {
		t.Errorf("sha = %q, want a full hash", sha)
	}
}

// Only the GitHub Actions app's suites say anything about workflow runs: another
// app's suite that never reports stays queued for good.
func TestActionsSuitesKeepsOnlyTheActionsApp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Path; got != "/repos/o/r/commits/deadbeef/check-suites" {
			t.Errorf("path = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":3,"check_suites":[
			{"id":1,"status":"queued","conclusion":null,"created_at":"2026-12-15T09:53:08Z","app":{"slug":"claude"}},
			{"id":2,"status":"completed","conclusion":"success","created_at":"2026-12-15T09:53:08Z","app":{"slug":"github-actions"}},
			{"id":3,"status":"queued","conclusion":null,"created_at":"2026-12-15T09:53:09Z","app":{"slug":"github-actions"}}]}`)
	}))
	defer srv.Close()

	c := &Client{Owner: "o", Repo: "r", token: "t", http: srv.Client(), base: srv.URL}
	suites, err := c.ActionsSuites(context.Background(), "deadbeef")
	if err != nil {
		t.Fatalf("ActionsSuites: %v", err)
	}
	if len(suites) != 2 || suites[0].ID != 2 || suites[1].ID != 3 {
		t.Fatalf("suites = %+v, want ids 2 and 3", suites)
	}
	if suites[1].Status != "queued" || suites[1].Conclusion != "" || suites[1].CreatedAt.IsZero() {
		t.Errorf("suite 3 = %+v", suites[1])
	}
	if want := "https://github.com/o/r/commit/deadbeef/checks?check_suite_id=3"; suites[1].HTMLURL != want {
		t.Errorf("url = %q, want %q", suites[1].HTMLURL, want)
	}
}

func TestRunsForSHACarriesTheCheckSuite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[{"id":1,"check_suite_id":77,"name":"ci","status":"completed","conclusion":"success"}]}`)
	}))
	defer srv.Close()

	c := &Client{Owner: "o", Repo: "r", token: "t", http: srv.Client(), base: srv.URL}
	runs, err := c.RunsForSHA(context.Background(), "deadbeef")
	if err != nil || len(runs) != 1 || runs[0].CheckSuiteID != 77 {
		t.Fatalf("runs = %+v, err = %v; want check suite 77", runs, err)
	}
}

// A sha GitHub does not hold was never pushed, or belongs to another
// repository: bad input (exit 2), where the run list alone read it as no runs.
func TestActionsSuitesUnknownCommitIsUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer srv.Close()

	c := &Client{Owner: "o", Repo: "r", token: "t", http: srv.Client(), base: srv.URL}
	_, err := c.ActionsSuites(context.Background(), "deadbeef")
	if ce := core.AsError(err); ce == nil || ce.Code != core.CodeUsage {
		t.Fatalf("err = %v, want a CodeUsage error", err)
	}
}
