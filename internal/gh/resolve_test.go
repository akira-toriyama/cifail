package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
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

// More runs than one page can be newer than the failure: the branch's page has to be asked
// for by status, and the commit's runs have to be read to the last page.
func TestResolveRunFindsFailureBehindAPageOfOtherRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/9"):
			_, _ = io.WriteString(w, `{"head":{"sha":"abc","ref":"feature"}}`)
		case q.Get("status") == "failure":
			_, _ = io.WriteString(w, `{"total_count":1,"workflow_runs":[
				{"id":2,"status":"completed","conclusion":"failure"}]}`)
		case q.Get("page") == "2":
			_, _ = io.WriteString(w, `{"total_count":101,"workflow_runs":[
				{"id":2,"status":"completed","conclusion":"failure"}]}`)
		default:
			page := strings.Repeat(`{"id":3,"status":"completed","conclusion":"success"},`, 100)
			_, _ = io.WriteString(w, `{"total_count":101,"workflow_runs":[`+strings.TrimSuffix(page, ",")+`]}`)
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

// `cifail --pr` printed the log of a red run that a newer green run had replaced, while
// `cifail wait --pr` called the same commit green (glyph-livefire pull request 247,
// 2026-12-24). `--branch` asks for the last failure in the history, so it keeps such a run.
func TestResolveRunByPRTakesOnlyARunThatCounts(t *testing.T) {
	const gate, ci, lint = 100, 200, 300
	list := func(runs ...apiRun) []apiRun { return runs }
	done := func(id, workflow int64, event, conclusion string) apiRun {
		return apiRun{ID: id, WorkflowID: workflow, Event: event, Status: "completed", Conclusion: conclusion}
	}
	going := func(id, workflow int64, status string) apiRun {
		return apiRun{ID: id, WorkflowID: workflow, Event: "pull_request", Status: status}
	}
	const (
		none     = "no failing run found for PR #9"
		replaced = none + ": run 1 failed, but a newer run of the same workflow and event replaced it: run 2 "
		wait     = "not all runs have finished: `cifail wait --pr 9 -R o/r` waits for the rest and prints the verdict"
	)
	for _, tc := range []struct {
		name   string
		runs   []apiRun // the newest first, as the API returns them
		pr     int64    // the run --pr takes; 0 = none
		miss   string   // the message when it takes none
		branch int64    // the run --branch takes; 0 = none
	}{
		{"an older red run, a newer green one",
			list(done(2, gate, "pull_request", "success"), done(1, gate, "pull_request", "failure")), 0, replaced + `(conclusion="success")`, 1},
		{"an older red run, a newer one that has not finished",
			list(going(2, gate, "queued"), done(1, gate, "pull_request", "failure")), 0, replaced + `(status="queued"); ` + wait, 1},
		{"an older red run, a newer cancelled one",
			list(done(2, gate, "pull_request", "cancelled"), done(1, gate, "pull_request", "failure")), 0,
			replaced + `(conclusion="cancelled"); ` + "`cifail --run 2 -R o/r` prints why run 2 concluded cancelled", 1},
		{"an older red run, a newer one that `cifail --run` does not take",
			list(done(2, gate, "pull_request", "action_required"), done(1, gate, "pull_request", "failure")), 0,
			replaced + `(conclusion="action_required")`, 1},
		{"an older red run, a newer green one, and an unfinished run of another workflow",
			list(going(3, ci, "in_progress"), done(2, gate, "pull_request", "success"), done(1, gate, "pull_request", "failure")), 0,
			replaced + `(conclusion="success"); ` + wait, 1},
		{"no red run, and two that have not finished",
			list(going(3, ci, "in_progress"), going(2, gate, "queued"), done(1, gate, "pull_request", "success")), 0, none + ": " + wait, 0},
		{"a cancelled run",
			list(done(2, ci, "pull_request", "success"), done(1, gate, "pull_request", "cancelled")), 0,
			none + ": `cifail --run 1 -R o/r` prints why run 1 concluded cancelled", 0},
		{"a cancelled run that a newer green one replaced",
			list(done(2, gate, "pull_request", "success"), done(1, gate, "pull_request", "cancelled")), 0, none, 0},
		{"a run that timed out, one that could not start, and one that has not finished",
			list(going(3, lint, "queued"), done(2, ci, "pull_request", "timed_out"), done(1, gate, "pull_request", "startup_failure")), 0,
			none + ": `cifail --run 2 -R o/r` prints why run 2 concluded timed_out; " +
				"`cifail --run 1 -R o/r` prints why run 1 concluded startup_failure; " + wait, 0},
		{"only green runs",
			list(done(2, ci, "pull_request", "success"), done(1, gate, "pull_request", "skipped")), 0, none, 0},
		{"an older green run, a newer red one",
			list(done(2, gate, "pull_request", "failure"), done(1, gate, "pull_request", "success")), 2, "", 2},
		{"a red run on each side of a green one",
			list(done(3, gate, "pull_request", "failure"), done(2, gate, "pull_request", "success"), done(1, gate, "pull_request", "failure")), 3, "", 3},
		{"a replaced red run beside a red run of another workflow",
			list(done(3, gate, "pull_request", "success"), done(2, gate, "pull_request", "failure"), done(1, ci, "pull_request", "failure")), 1, "", 2},
		{"a newer green run that another event started",
			list(done(2, gate, "pull_request", "success"), done(1, gate, "push", "failure")), 1, "", 1},
		{"a newer green run of another workflow",
			list(done(2, ci, "pull_request", "success"), done(1, gate, "pull_request", "failure")), 1, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/pulls/9") {
					_, _ = io.WriteString(w, `{"head":{"sha":"abc","ref":"feature"}}`)
					return
				}
				runs := tc.runs
				if want := r.URL.Query().Get("status"); want != "" {
					runs = slices.DeleteFunc(slices.Clone(runs), func(r apiRun) bool { return r.Conclusion != want })
				}
				_ = json.NewEncoder(w).Encode(apiRunList{TotalCount: len(runs), Runs: runs})
			}))
			defer srv.Close()
			c := testClient(srv)

			for name, resolve := range map[string]func(context.Context, Target) (model.Run, error){
				"ResolveRun": c.ResolveRun, "ResolveRedRun": c.ResolveRedRun,
			} {
				if run, err := resolve(context.Background(), Target{Branch: "feature"}); (err != nil) != (tc.branch == 0) || run.ID != tc.branch {
					t.Errorf("%s by branch = (run %d, %v), want run %d", name, run.ID, err, tc.branch)
				}
				run, err := resolve(context.Background(), Target{PR: 9})
				if tc.pr != 0 {
					if err != nil || run.ID != tc.pr {
						t.Errorf("%s by PR = (run %d, %v), want run %d", name, run.ID, err, tc.pr)
					}
					continue
				}
				if ce := core.AsError(err); ce == nil || ce.Code != core.CodeNoFailure || ce.Msg != tc.miss {
					t.Errorf("%s by PR = (run %d, %v), want code 1 with %q", name, run.ID, err, tc.miss)
				}
			}
		})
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

// ResolveRedRun is what explains the runs that prq calls failing. ResolveRun stays with
// `failure`, because flake and delta compare failed jobs.
func TestResolveRunByIDConclusions(t *testing.T) {
	for _, tc := range []struct {
		status, conclusion string
		run, redRun        bool
		message            string
	}{
		{"completed", "failure", true, true, ""},
		{"completed", "cancelled", false, true, `run 42 did not fail (conclusion="cancelled")`},
		{"completed", "timed_out", false, true, `run 42 did not fail (conclusion="timed_out")`},
		{"completed", "startup_failure", false, true, `run 42 did not fail (conclusion="startup_failure")`},
		{"completed", "success", false, false, `run 42 did not fail (conclusion="success")`},
		{"completed", "skipped", false, false, `run 42 did not fail (conclusion="skipped")`},
		{"completed", "neutral", false, false, `run 42 did not fail (conclusion="neutral")`},
		{"completed", "action_required", false, false, `run 42 did not fail (conclusion="action_required")`},
		{"in_progress", "", false, false,
			"run 42 has not finished (status=\"in_progress\"): `cifail wait --run 42 -R o/r` waits for it and prints the verdict"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"id":42,"status":%q,"conclusion":%q}`, tc.status, tc.conclusion)
		}))
		c := testClient(srv)
		for _, r := range []struct {
			name    string
			resolve func(context.Context, Target) (model.Run, error)
			accepts bool
		}{{"ResolveRun", c.ResolveRun, tc.run}, {"ResolveRedRun", c.ResolveRedRun, tc.redRun}} {
			run, err := r.resolve(context.Background(), Target{RunID: 42})
			if run.ID != 42 {
				t.Errorf("%s of a %q run: ID = %d, want 42", r.name, tc.conclusion, run.ID)
			}
			if r.accepts {
				if err != nil {
					t.Errorf("%s of a %q run: %v", r.name, tc.conclusion, err)
				}
				continue
			}
			if ce := core.AsError(err); ce == nil || ce.Code != core.CodeNoFailure || ce.Msg != tc.message {
				t.Errorf("%s of a %q run: err = %v, want code 1 with %q", r.name, tc.conclusion, err, tc.message)
			}
			// collect tells an unfinished run by the type, and reads the status off the run
			// that comes next to the error.
			_, typed := errors.AsType[*core.UnfinishedRunError](err)
			if typed != (tc.status != "completed") || run.Status != tc.status || run.Conclusion != tc.conclusion {
				t.Errorf("%s of a %s run: UnfinishedRunError = %v, next to the run %+v", r.name, tc.status, typed, run)
			}
		}
		srv.Close()
	}
}

func TestResolveRedRunByPRAndBranchTakesOnlyAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pulls/9") {
			_, _ = io.WriteString(w, `{"head":{"sha":"abc","ref":"feature"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"total_count":2,"workflow_runs":[
			{"id":3,"status":"completed","conclusion":"cancelled"},
			{"id":2,"status":"completed","conclusion":"failure"}]}`)
	}))
	defer srv.Close()

	for _, target := range []Target{{Branch: "main"}, {PR: 9}} {
		if run, err := testClient(srv).ResolveRedRun(context.Background(), target); err != nil || run.ID != 2 {
			t.Errorf("ResolveRedRun(%+v) = (run %d, %v), want the failure (2)", target, run.ID, err)
		}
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

// For about a second after a push, the pulls API names the commit before it.
func TestPullHeadSHAReadsTheBranch(t *testing.T) {
	const (
		open   = `{"state":"open","head":{"sha":"before","ref":"wo/a b","repo":{"full_name":"o/r"}}}`
		fork   = `{"state":"open","head":{"sha":"before","ref":"wo/a#b","repo":{"full_name":"f/r2"}}}`
		closed = `{"state":"closed","head":{"sha":"before","ref":"wo/a b","repo":{"full_name":"o/r"}}}`
		gone   = `{"state":"open","head":{"sha":"before","ref":"wo/a b","repo":null}}`
		pushed = `{"object":{"sha":"pushed"}}`
		own    = "/repos/o/r/git/ref/heads/wo/a%20b"
	)
	for _, tc := range []struct {
		name, pull string
		status     int
		body       string
		want       string
		wantAsked  string // "" = the branch is not asked for
	}{
		{"open", open, 200, pushed, "pushed", own},
		{"open, from a fork", fork, 200, pushed, "pushed", "/repos/f/r2/git/ref/heads/wo/a%23b"},
		{"closed", closed, 200, pushed, "before", ""},
		{"the fork is gone", gone, 200, pushed, "before", ""},
		{"the branch is gone", open, 404, `{"message":"Not Found"}`, "before", own},
		{"the fork cannot be read", open, 403, `{"message":"Resource not accessible"}`, "before", own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/o/r/pulls/9" {
					_, _ = io.WriteString(w, tc.pull)
					return
				}
				asked = r.URL.EscapedPath()
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			sha, err := testClient(srv).PullHeadSHA(context.Background(), 9)
			if err != nil || sha != tc.want {
				t.Errorf("PullHeadSHA = (%q, %v), want %q", sha, err, tc.want)
			}
			if asked != tc.wantAsked {
				t.Errorf("asked for the branch at %q, want %q", asked, tc.wantAsked)
			}
		})
	}
}

// Both errors make `wait` ask again. The head.sha at hand could be the commit before the
// push, so it does not stand in for the branch. GitHub also answers 403 for a rate limit.
func TestPullHeadSHAKeepsAnErrorThatPasses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		limited bool
	}{
		{"a rate limit", 403, true},
		{"a server error", 502, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/o/r/pulls/9" {
					_, _ = io.WriteString(w, `{"state":"open","head":{"sha":"before","ref":"b","repo":{"full_name":"o/r"}}}`)
					return
				}
				if tc.limited {
					w.Header().Set("X-RateLimit-Remaining", "0")
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			sha, err := testClient(srv).PullHeadSHA(context.Background(), 9)
			_, limited := errors.AsType[*core.RateLimitError](err)
			_, transient := errors.AsType[*core.TransientError](err)
			if sha != "" || limited != tc.limited || transient == tc.limited {
				t.Errorf("PullHeadSHA = (%q, %v), want no sha and a rate limit (%v) or a transient error (%v)",
					sha, err, tc.limited, !tc.limited)
			}
		})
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
