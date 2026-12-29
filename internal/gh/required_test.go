package gh

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
)

func TestMissingChecks(t *testing.T) {
	const (
		pull     = "/repos/o/r/pulls/9"
		branch   = "/repos/o/r/branches/release/1%23x"
		rules    = "/repos/o/r/rules/branches/release/1%23x?per_page=100"
		runs     = "/repos/o/r/commits/abc/check-runs?per_page=100&page="
		statuses = "/repos/o/r/commits/abc/status?per_page=100&page="

		open       = `{"state":"open","base":{"ref":"release/1#x"},"head":{"sha":"abc"}}`
		protected  = `{"protection":{"required_status_checks":{"contexts":["build","lint / lint","cla"]}}}`
		free       = `{"protection":{"enabled":false,"required_status_checks":{"contexts":[]}}}`
		ruleset    = `[{"type":"deletion"},{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"},{"context":"docs"}]}}]`
		noStatuses = `{"state":"pending","total_count":0,"statuses":[]}`
		forbidden  = "403"
	)
	// script is every path that GitHub answers, with the body of a 200, or 403.
	script := func(change map[string]string) map[string]string {
		s := map[string]string{pull: open, branch: protected, rules: `[]`,
			runs + "1":     `{"total_count":1,"check_runs":[{"name":"CodeQL","status":"completed"}]}`,
			statuses + "1": noStatuses}
		for path, body := range change {
			s[path] = body
		}
		return s
	}
	missing := func(names ...string) MissingChecks { return MissingChecks{Base: "release/1#x", Names: names} }
	unfinished := func(m MissingChecks, name string) MissingChecks { m.Unfinished = []string{name}; return m }
	for _, tc := range []struct {
		name   string
		answer map[string]string
		want   MissingChecks
	}{
		{"branch protection requires them", script(nil), missing("build", "lint / lint", "cla")},
		{"a ruleset requires them", script(map[string]string{branch: free, rules: ruleset}), missing("build", "docs")},
		{"both require one of them", script(map[string]string{rules: ruleset}), missing("build", "lint / lint", "cla", "docs")},
		{"a check run and a status have reported, whatever they say", script(map[string]string{
			runs + "1":     `{"total_count":1,"check_runs":[{"name":"build","status":"completed","conclusion":"failure"}]}`,
			statuses + "1": `{"total_count":1,"statuses":[{"context":"cla","state":"error"}]}`}), missing("lint / lint")},
		{"they are on two pages", script(map[string]string{
			runs + "1": `{"total_count":2,"check_runs":[{"name":"build","status":"completed"}]}`,
			runs + "2": `{"total_count":2,"check_runs":[{"name":"lint / lint","status":"completed"}]}`}), missing("cla")},
		{"another check runs", script(map[string]string{
			runs + "1": `{"total_count":1,"check_runs":[{"name":"build","status":"in_progress"}]}`}), unfinished(missing("lint / lint", "cla"), "build")},
		{"another status is pending", script(map[string]string{
			statuses + "1": `{"total_count":1,"statuses":[{"context":"cla","state":"pending"}]}`}), unfinished(missing("build", "lint / lint"), "cla")},
		// GitHub answers so on a private repository of a free account.
		{"the rulesets may not be read", script(map[string]string{rules: forbidden}), missing("build", "lint / lint", "cla")},

		{"none is required", script(map[string]string{branch: free}), MissingChecks{}},
		{"the pull request is merged", script(map[string]string{pull: `{"state":"closed","merged":true,"base":{"ref":"release/1#x"}}`}), MissingChecks{}},
		{"what is required may not be read", script(map[string]string{branch: forbidden, rules: forbidden}), MissingChecks{}},
		{"what was reported may not be read", script(map[string]string{runs + "1": forbidden}), MissingChecks{}},
		{"the statuses may not be read", script(map[string]string{statuses + "1": forbidden}), MissingChecks{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, ok := tc.answer[r.URL.RequestURI()]
				switch {
				case !ok:
					t.Errorf("asked for %s", r.URL.RequestURI())
					w.WriteHeader(http.StatusNotFound)
				case body == forbidden:
					w.WriteHeader(http.StatusForbidden)
				default:
					_, _ = io.WriteString(w, body)
				}
			}))
			defer srv.Close()

			got, err := testClient(srv).MissingChecks(context.Background(), 9, "abc")
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("MissingChecks = (%+v, %v), want %+v", got, err, tc.want)
			}
		})
	}
}

// Read as "may not be read", a rate limit would let wait print success.
func TestMissingChecksKeepsARateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/pulls/9" {
			_, _ = io.WriteString(w, `{"state":"open","base":{"ref":"main"}}`)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	_, err := testClient(srv).MissingChecks(context.Background(), 9, "abc")
	if _, limited := errors.AsType[*core.RateLimitError](err); !limited {
		t.Errorf("err = %v, want a rate limit", err)
	}
}
