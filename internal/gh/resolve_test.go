package gh

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
)

func testClient(srv *httptest.Server) *Client {
	return &Client{Owner: "o", Repo: "r", token: "t", http: srv.Client(), base: srv.URL}
}

func TestResolveRunBranchPicksNewestCompletedFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/actions/runs") {
			t.Errorf("path = %q, want .../actions/runs", r.URL.Path)
		}
		if got := r.URL.Query().Get("branch"); got != "main" {
			t.Errorf("branch = %q, want main", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":3,"workflow_runs":[
			{"id":1,"status":"in_progress","conclusion":null},
			{"id":2,"status":"completed","conclusion":"failure","head_sha":"abc","workflow_id":5,"html_url":"h2"},
			{"id":3,"status":"completed","conclusion":"success"}]}`)
	}))
	defer srv.Close()

	run, err := testClient(srv).ResolveRun(context.Background(), Target{Branch: "main"})
	if err != nil {
		t.Fatalf("ResolveRun: %v", err)
	}
	if run.ID != 2 || run.WorkflowID != 5 {
		t.Errorf("run = %+v, want the completed failure (id 2, workflow 5)", run)
	}
}

// More runs than one page can be newer than the failure, so the page has to be asked for
// by status.
func TestResolveRunFindsFailureBehindAPageOfOtherRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/9"):
			_, _ = io.WriteString(w, `{"head":{"sha":"abc","ref":"feature"}}`)
		case r.URL.Query().Get("status") == "failure":
			_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[
				{"id":2,"status":"completed","conclusion":"failure"}]}`)
		default:
			page := strings.Repeat(`{"id":3,"status":"completed","conclusion":"success"},`, 30)
			_, _ = io.WriteString(w, `{"total_count":31,"workflow_runs":[`+strings.TrimSuffix(page, ",")+`]}`)
		}
	}))
	defer srv.Close()

	for _, target := range []Target{{Branch: "main"}, {PR: 9}} {
		run, err := testClient(srv).ResolveRun(context.Background(), target)
		if err != nil {
			t.Errorf("ResolveRun(%+v): %v", target, err)
			continue
		}
		if run.ID != 2 {
			t.Errorf("ResolveRun(%+v) = run %d, want the failure (2)", target, run.ID)
		}
	}
}

func TestResolveRunNoFailingRunIsSoftMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[
			{"id":3,"status":"completed","conclusion":"success"}]}`)
	}))
	defer srv.Close()

	_, err := testClient(srv).ResolveRun(context.Background(), Target{Branch: "main"})
	if ce := core.AsError(err); ce == nil || ce.Code != core.CodeNoFailure {
		t.Fatalf("err = %v, want a CodeNoFailure soft miss", err)
	}
}

func TestResolveRunByIDNonFailureIsSoftMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/actions/runs/42") {
			t.Errorf("path = %q, want .../actions/runs/42", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":42,"status":"completed","conclusion":"success","html_url":"h"}`)
	}))
	defer srv.Close()

	run, err := testClient(srv).ResolveRun(context.Background(), Target{RunID: 42})
	if ce := core.AsError(err); ce == nil || ce.Code != core.CodeNoFailure {
		t.Fatalf("err = %v, want a CodeNoFailure soft miss", err)
	}
	if run.ID != 42 {
		t.Errorf("run.ID = %d, want 42 (metadata still returned on a soft miss)", run.ID)
	}
}

func TestResolveRunPRWithoutHeadSHA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pulls/9") {
			t.Errorf("path = %q, want .../pulls/9", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"head":{"sha":"","ref":"feature"}}`)
	}))
	defer srv.Close()

	_, err := testClient(srv).ResolveRun(context.Background(), Target{PR: 9})
	if ce := core.AsError(err); ce == nil || ce.Code != core.CodeAPI {
		t.Fatalf("err = %v, want a CodeAPI error", err)
	}
}

func TestResolveRunZeroTargetIsUsage(t *testing.T) {
	c := &Client{Owner: "o", Repo: "r", token: "t", http: http.DefaultClient, base: "http://127.0.0.1:0"}
	_, err := c.ResolveRun(context.Background(), Target{})
	if ce := core.AsError(err); ce == nil || ce.Code != core.CodeUsage {
		t.Fatalf("err = %v, want a CodeUsage error", err)
	}
}

func TestRunByID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/actions/runs/42") {
			t.Errorf("path = %q, want .../actions/runs/42", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":42,"name":"release","status":"in_progress","conclusion":null,"event":"workflow_dispatch","head_sha":"abc","html_url":"h"}`)
	}))
	defer srv.Close()

	run, err := testClient(srv).Run(context.Background(), 42)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if run.ID != 42 || run.Status != "in_progress" || run.HeadSHA != "abc" || run.Event != "workflow_dispatch" {
		t.Errorf("unexpected run: %+v", run)
	}
}

func TestPullHeadSHA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pulls/9") {
			t.Errorf("path = %q, want .../pulls/9", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"head":{"sha":"feedface","ref":"feature"}}`)
	}))
	defer srv.Close()

	sha, err := testClient(srv).PullHeadSHA(context.Background(), 9)
	if err != nil || sha != "feedface" {
		t.Fatalf("PullHeadSHA = (%q, %v), want feedface", sha, err)
	}
}

// A branch name keeps its slashes in the path; only each segment is escaped.
func TestResolveCommit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.EscapedPath(), "/commits/wo/a%20b") {
			t.Errorf("path = %q, want .../commits/wo/a%%20b", r.URL.EscapedPath())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"sha":"1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"}`)
	}))
	defer srv.Close()

	sha, err := testClient(srv).ResolveCommit(context.Background(), "wo/a b")
	if err != nil || sha != "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112" {
		t.Fatalf("ResolveCommit = (%q, %v)", sha, err)
	}
}

// A ref GitHub does not know is bad input (exit 2), whichever of the two
// statuses GitHub answers with; any other status stays an API error (exit 3).
func TestResolveCommitUnknownRef(t *testing.T) {
	cases := []struct {
		status int
		want   core.Code
	}{
		{http.StatusUnprocessableEntity, core.CodeUsage},
		{http.StatusNotFound, core.CodeUsage},
		{http.StatusInternalServerError, core.CodeAPI},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		_, err := testClient(srv).ResolveCommit(context.Background(), "nope")
		srv.Close()
		if ce := core.AsError(err); ce == nil || ce.Code != tc.want {
			t.Errorf("status %d: err = %v, want code %d", tc.status, err, tc.want)
		}
	}
}
