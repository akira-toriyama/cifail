package gh

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
)

func zipArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %q: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

// The entry names are GitHub's own, from the archives of these runs on 2026-12-23: cifail
// 50743404318, home-assistant/core 51246620586, eslint/eslint 51247674763 and
// 51247673998, babel/babel 51205883320, projects 47935166630.
func TestLogArchiveFindsAJobByItsDisplayName(t *testing.T) {
	for job, file := range map[string]string{
		"sync / sync":                            "sync _ sync",
		"Run postgres:12.22 tests Python 3.14":   "Run postgres12.22 tests Python 3.14",
		"Test (macOS-latest, lts/*)":             "Test (macOS-latest, lts_)",
		"Are the types wrong? (eslint, .)":       "Are the types wrong (eslint, .)",
		"Test on Node.js >=27.0.0-alpha <27.0.0": "Test on Node.js =27.0.0-alpha 27.0.0",
		"remind (PROJECTS_REPO_READ_PAT, akira-toriyama/projects, e-j6a8, upstream-watch の repo watch st...": "remind (PROJECTS_REPO_READ_PAT, akira-toriyama_projects, e-j6a8, upstream-watch の repo watch st...",
	} {
		t.Run(job, func(t *testing.T) {
			a, err := parseLogZip(zipArchive(t, map[string]string{
				"0_" + file + ".txt":       "whole job log",
				file + "/1_Set up job.txt": "set up job log",
				file + "/6_go test.txt":    "go test log",
				file + "/system.txt":       "runner diagnostics",
			}))
			if err != nil {
				t.Fatalf("parseLogZip: %v", err)
			}
			if got, ok := a.JobLog(job); !ok || got != "whole job log" {
				t.Errorf("JobLog = (%q, %v), want the whole job log", got, ok)
			}
			if got, ok := a.StepLog(job, 6); !ok || got != "go test log" {
				t.Errorf("StepLog(6) = (%q, %v), want the go test step log", got, ok)
			}
			if got, ok := a.StepLog(job, 1); !ok || got != "set up job log" {
				t.Errorf("StepLog(1) = (%q, %v), want the set-up-job step log", got, ok)
			}
			if _, ok := a.StepLog(job, 999); ok {
				t.Error("StepLog(999) = ok, want miss")
			}
		})
	}
}

func TestLogArchiveNeverGivesAnotherJobsLog(t *testing.T) {
	long := strings.Repeat("a", 90)
	for _, tc := range []struct{ inArchive, asked string }{
		{"テスト", "ビルド"},
		{"test (11, 1)", "test (1, 11)"},
		{"test (ubuntu, 2.0)", "test (ubuntu, 20)"},
		{"Build", "build"},
		{long, long + "b"},
	} {
		a, err := parseLogZip(zipArchive(t, map[string]string{
			"0_" + tc.inArchive + ".txt":    "log",
			tc.inArchive + "/3_go test.txt": "step log",
		}))
		if err != nil {
			t.Fatalf("parseLogZip: %v", err)
		}
		if got, ok := a.JobLog(tc.asked); ok {
			t.Errorf("JobLog(%q) = %q, the log of %q", tc.asked, got, tc.inArchive)
		}
		if got, ok := a.StepLog(tc.asked, 3); ok {
			t.Errorf("StepLog(%q, 3) = %q, the log of %q", tc.asked, got, tc.inArchive)
		}
	}
}

func TestJobLogByID(t *testing.T) {
	for _, tc := range []struct {
		status  int
		ok, err bool
	}{
		{http.StatusOK, true, false},
		{http.StatusNotFound, false, false},
		{http.StatusGone, false, false},
		{http.StatusBadGateway, false, true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/actions/jobs/7/logs") {
					t.Errorf("path = %q, want .../actions/jobs/7/logs", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "the log")
			}))
			defer srv.Close()

			log, ok, err := testClient(srv).JobLogByID(context.Background(), 7)
			if ok != tc.ok || (err != nil) != tc.err || (ok && log != "the log") {
				t.Errorf("JobLogByID = (%q, %v, %v)", log, ok, err)
			}
		})
	}
}

func TestParseLogZipRejectsNonZip(t *testing.T) {
	_, err := parseLogZip([]byte("this is not a zip archive"))
	if err == nil {
		t.Fatal("parseLogZip(non-zip) = nil error, want an API error")
	}
	if code := core.ExitCode(err); code != int(core.CodeAPI) {
		t.Errorf("exit code = %d, want %d (CodeAPI)", code, core.CodeAPI)
	}
}
