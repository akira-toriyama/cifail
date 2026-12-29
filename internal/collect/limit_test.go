package collect

import (
	"context"
	"testing"

	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/model"
)

const refused = "gh: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 9C30 (HTTP 403)"

// The logs are shortened from steps that failed in akira-toriyama/dotfiles on 2026-12-27.
func TestLimitedAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  []string
		want bool
	}{
		{"the command that was refused is the last one",
			[]string{"10 ##[group]Run gh api", "20 " + refused, "20 ##[error]Process completed with exit code 1."}, true},
		{"the rest of a JSON answer follows",
			[]string{`20   "message": "API rate limit exceeded for installation. If you reach out",`, `20   "documentation_url": "https://docs.github.com",`,
				`20   "status": "403"`, "20 }", "20 ##[error]Process completed with exit code 1."}, true},
		{"an action reports it as its error",
			[]string{"19 start", "20 ##[error]HttpError: API rate limit exceeded for installation."}, true},
		{"the next step failed in the same second",
			[]string{"20 " + refused, "20 ##[error]Process completed with exit code 1.", "20 ##[group]Run glyph lint", "20 line", "20 line", "20 line", "20 line", "20 line",
				"20 glyph: command not found", "20 ##[error]Process completed with exit code 127."}, true},

		{"review-gate warns and fails for its own reason",
			[]string{"20 " + refused, "20 ##[warning]could not write the gate's comment", "20 ##[error]91 changed lines exceed the threshold 10",
				"20 review-gate: FAIL review-needed", "20 ##[error]Process completed with exit code 1."}, false},
		{"the step went on after a refused command",
			[]string{"12 " + refused, "12 ##[error]Process completed with exit code 1.", "20 --- FAIL: TestX", "20 ##[error]Process completed with exit code 1."}, false},
		{"the step had failed before the refused command",
			[]string{"19 ##[error]glyph lint: the subject is too long", "20 " + refused, "20 ##[error]Process completed with exit code 1."}, false},
		{"the next step was refused in the same second",
			[]string{"20 ##[error]glyph lint: the subject is too long", "20 ##[error]Process completed with exit code 3.", "20 ##[group]Run gh api",
				"20 " + refused, "20 ##[error]Process completed with exit code 1."}, false},
		{"the message is far above the error",
			[]string{"20 " + refused, "20 a", "20 b", "20 c", "20 d", "20 e", "20 f", "20 ##[error]Process completed with exit code 1."}, false},
		{"the limit of a person's token",
			[]string{"20 gh: API rate limit exceeded for user ID 1", "20 ##[error]Process completed with exit code 1."}, false},
		{"no error line", []string{"20 " + refused}, false},
		{"no log", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, ok := limitedAt(jobLog(tc.log))
			if ok != tc.want {
				t.Fatalf("limited = %v, want %v", ok, tc.want)
			}
			if ok && !at.Equal(second(20)) {
				t.Errorf("at = %s, want %s", at, second(20))
			}
		})
	}
}

func TestCollectNotesTheJobsThatTheRateLimitEnded(t *testing.T) {
	limited := jobLog([]string{"20 " + refused, "20 ##[error]Process completed with exit code 1."})
	later := jobLog([]string{"45 " + refused, "45 ##[error]Process completed with exit code 1."})
	broken := jobLog([]string{"50 --- FAIL: TestX", "50 ##[error]Process completed with exit code 1."})
	step := []gh.FailedStep{{Number: 2, Name: "s"}}
	// The job "test" has a second failed step, which the limit ended in every case.
	jobs := []gh.FailedJob{{ID: 7, Name: "sync", Steps: step}, {ID: 8, Name: "lint", Steps: step},
		{ID: 9, Name: "test", Steps: []gh.FailedStep{{Number: 2, Name: "s"}, {Number: 3, Name: "comment"}}}}

	for _, tc := range []struct {
		name             string
		sync, lint, test string
		want             string
	}{
		{"one job", limited, broken, broken,
			`job "sync" failed on GitHub's API rate limit for GitHub Actions, not on the content of the commit; ` +
				"the limit resets by 2026-12-21T07:31:20Z, and then `gh run rerun 42 --failed` runs the failed jobs again"},
		{"two jobs, and the time of the later one", limited, later, broken,
			`jobs "sync", "lint" failed on GitHub's API rate limit for GitHub Actions, not on the content of the commit; ` +
				"the limit resets by 2026-12-21T07:31:45Z, and then `gh run rerun 42 --failed` runs the failed jobs again"},
		{"none", broken, broken, broken, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeGH{
				run:        model.Run{ID: 42, Conclusion: "failure"},
				failedJobs: jobs,
				archive:    fakeArchive{stepLogs: map[string]map[int]string{"sync": {2: tc.sync}, "lint": {2: tc.lint}, "test": {2: tc.test, 3: limited}}},
			}
			res, err := collectFrom(context.Background(), f, gh.Target{RunID: 42}, extract.Default(), false)
			if err != nil {
				t.Fatalf("collectFrom: %v", err)
			}
			if res.Note != tc.want {
				t.Errorf("note:\n got %s\nwant %s", res.Note, tc.want)
			}
		})
	}
}
