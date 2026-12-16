package gh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

// statusError maps GitHub's non-200 responses to actionable messages. The
// discriminator between "rate limited" and "no access" on a 403 is the
// X-RateLimit-Remaining header, and every case must be a CodeAPI error.
func TestStatusError(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		rateHeader string // "" = header absent
		body       string
		wantSubstr string
	}{
		{"rate limited", http.StatusForbidden, "0", `{"message":"API rate limit exceeded"}`, "rate limit"},
		{"forbidden without rate header", http.StatusForbidden, "", `{"message":"Resource not accessible"}`, "token may lack access"},
		{"not found", http.StatusNotFound, "", `{"message":"Not Found"}`, "not found"},
		{"server error", http.StatusInternalServerError, "", "boom", "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.rateHeader != "" {
					w.Header().Set("X-RateLimit-Remaining", tc.rateHeader)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := testClient(srv).getRaw(context.Background(), "/x")
			if err == nil {
				t.Fatalf("getRaw on %d = nil error, want an API error", tc.status)
			}
			if code := core.ExitCode(err); code != int(core.CodeAPI) {
				t.Errorf("exit code = %d, want %d (CodeAPI)", code, core.CodeAPI)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantSubstr)
			}
		})
	}
}

func TestRateLimitReset(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name    string
		status  int
		headers map[string]string
		msg     string
		want    time.Duration // after now; -1 = not a rate limit
	}{
		{"hourly quota", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000090"}, "", 90 * time.Second},
		{"hourly quota as 429", 429, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000090"}, "", 90 * time.Second},
		{"retry-after wins", 403, map[string]string{"Retry-After": "30", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000090"}, "", 30 * time.Second},
		{"secondary limit named only in the message", 403, map[string]string{"X-RateLimit-Remaining": "4000"}, "You have exceeded a secondary rate limit.", time.Minute},
		{"429 without headers", 429, nil, "", time.Minute},
		{"no access", 403, map[string]string{"X-RateLimit-Remaining": "4000"}, "Resource not accessible", -1},
		{"bad token", 401, map[string]string{"X-RateLimit-Remaining": "0"}, "Bad credentials", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			got, limited := rateLimitReset(&http.Response{StatusCode: tc.status, Header: h}, tc.msg, now)
			if limited != (tc.want >= 0) {
				t.Fatalf("limited = %v", limited)
			}
			if limited && got.Sub(now) != tc.want {
				t.Errorf("resets %s after now, want %s", got.Sub(now), tc.want)
			}
		})
	}
}
