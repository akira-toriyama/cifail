package gh

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFailedJobsFiltersAndKeepsFailingSteps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/actions/runs/42/jobs") {
			t.Errorf("path = %q, want .../actions/runs/42/jobs", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":3,"jobs":[
			{"id":1,"name":"lint","conclusion":"success","steps":[
				{"number":1,"name":"vet","conclusion":"success"}]},
			{"id":2,"name":"test","conclusion":"failure","html_url":"h2","steps":[
				{"number":3,"name":"build","conclusion":"success"},
				{"number":5,"name":"go test","conclusion":"failure","started_at":"2026-12-21T06:31:19Z","completed_at":"2026-12-21T06:31:26Z"},
				{"number":6,"name":"report","conclusion":"failure","started_at":null,"completed_at":null}]},
			{"id":3,"name":"deploy","conclusion":"failure","html_url":"h3","steps":[]}]}`)
	}))
	defer srv.Close()

	failed, err := testClient(srv).FailedJobs(context.Background(), 42)
	if err != nil {
		t.Fatalf("FailedJobs: %v", err)
	}
	if len(failed) != 2 {
		t.Fatalf("got %d failed jobs, want 2 (the success job dropped)", len(failed))
	}
	if failed[0].Name != "test" || len(failed[0].Steps) != 2 {
		t.Fatalf("first failed job = %+v, want 'test' with its two failing steps", failed[0])
	}
	if s := failed[0].Steps[0]; s.Number != 5 || s.Name != "go test" {
		t.Errorf("kept step = %+v, want the failing 'go test' step (number 5)", s)
	} else if got := s.CompletedAt.Sub(s.StartedAt); got != 7*time.Second {
		t.Errorf("step took %v, want the 7s between its times", got)
	}
	if s := failed[0].Steps[1]; !s.StartedAt.IsZero() || !s.CompletedAt.IsZero() {
		t.Errorf("times of a step without them = %v, %v, want zero", s.StartedAt, s.CompletedAt)
	}
	if failed[1].Name != "deploy" || len(failed[1].Steps) != 0 {
		t.Errorf("second failed job = %+v, want 'deploy' with no steps", failed[1])
	}
}

// GitHub calls a job that ran into its timeout-minutes cancelled (denoland/deno run
// 51029382862), but its API documents timed_out too.
func TestFailedJobsKeepsATimedOutJob(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"total_count":2,"jobs":[
			{"id":1,"name":"lint","conclusion":"cancelled"},
			{"id":2,"name":"test","conclusion":"timed_out","steps":[
				{"number":1,"name":"build","conclusion":"success"},
				{"number":2,"name":"go test","conclusion":"timed_out"},
				{"number":3,"name":"report","conclusion":"skipped"}]}]}`)
	}))
	defer srv.Close()

	failed, err := testClient(srv).FailedJobs(context.Background(), 42)
	if err != nil {
		t.Fatalf("FailedJobs: %v", err)
	}
	if len(failed) != 1 || failed[0].Name != "test" || len(failed[0].Steps) != 1 || failed[0].Steps[0].Name != "go test" {
		t.Errorf("failed = %+v, want the timed-out job with its timed-out step", failed)
	}
}

func TestFailedJobsMarksASharedLogName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"total_count":4,"jobs":[
			{"id":1,"name":"build","conclusion":"success"},
			{"id":2,"name":"build","conclusion":"failure"},
			{"id":3,"name":"test (1, 11)","conclusion":"failure"},
			{"id":4,"name":"test (11, 1)","conclusion":"success"}]}`)
	}))
	defer srv.Close()

	failed, err := testClient(srv).FailedJobs(context.Background(), 42)
	if err != nil {
		t.Fatalf("FailedJobs: %v", err)
	}
	if len(failed) != 2 || !failed[0].SharesLogName || failed[1].SharesLogName {
		t.Errorf("failed = %+v, want only build to share its log name", failed)
	}
}

func TestFailedJobsPaginates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = io.WriteString(w, `{"total_count":2,"jobs":[
				{"id":1,"name":"a","conclusion":"failure"}]}`)
		case "2":
			_, _ = io.WriteString(w, `{"total_count":2,"jobs":[
				{"id":2,"name":"b","conclusion":"failure"}]}`)
		default:
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
			_, _ = io.WriteString(w, `{"total_count":2,"jobs":[]}`)
		}
	}))
	defer srv.Close()

	failed, err := testClient(srv).FailedJobs(context.Background(), 42)
	if err != nil {
		t.Fatalf("FailedJobs: %v", err)
	}
	if len(failed) != 2 || failed[0].Name != "a" || failed[1].Name != "b" {
		t.Fatalf("failed = %+v, want both pages' jobs a and b", failed)
	}
}
