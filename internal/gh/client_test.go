package gh

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

// Only the X-RateLimit-Remaining header tells a rate limit from missing access on a
// 403.
func TestStatusError(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		rateHeader string // "" = header absent
		body       string
		wantSubstr string
		transient  bool
	}{
		{"rate limited", http.StatusForbidden, "0", `{"message":"API rate limit exceeded"}`, "rate limit", false},
		{"forbidden without rate header", http.StatusForbidden, "", `{"message":"Resource not accessible"}`, "token may lack access", false},
		{"not found", http.StatusNotFound, "", `{"message":"Not Found"}`, "not found", false},
		{"unprocessable", http.StatusUnprocessableEntity, "", "", "failed (422)", false},
		{"server error", http.StatusInternalServerError, "", "boom", "failed (500 Internal Server Error)", true},
		{"bad gateway", http.StatusBadGateway, "", "<html>", "failed (502 Bad Gateway)", true},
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

			_, _, err := testClient(srv).getRaw(context.Background(), "/x")
			if err == nil {
				t.Fatalf("getRaw on %d = nil error, want an API error", tc.status)
			}
			if code := core.ExitCode(err); code != int(core.CodeAPI) {
				t.Errorf("exit code = %d, want %d (CodeAPI)", code, core.CodeAPI)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantSubstr)
			}
			if got := isTransient(err); got != tc.transient {
				t.Errorf("transient = %v, want %v", got, tc.transient)
			}
		})
	}
}

func isTransient(err error) bool {
	_, ok := errors.AsType[*core.TransientError](err)
	return ok
}

func TestTransportErrorsAreTransient(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte(`{"id":`))
	}))
	defer cut.Close()

	timeout := testClient(slow)
	timeout.http.Timeout = 50 * time.Millisecond
	for name, c := range map[string]*Client{
		"refused connection": testClient(closed), "timeout": timeout, "body cut short": testClient(cut),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := c.Run(context.Background(), 1); !isTransient(err) {
				t.Errorf("err = %v, want a transient error", err)
			}
		})
	}

	t.Run("cancelled by the caller", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := testClient(cut).Run(ctx, 1); err == nil || isTransient(err) {
			t.Errorf("err = %v, want an error that is not transient", err)
		}
	})
}

// The log endpoint redirects to a storage URL whose query carries the signature.
func TestTransportErrorKeepsTheSignedURLOut(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, closed.URL+"/logs?signature=secret", http.StatusFound)
	}))
	defer srv.Close()
	_, err := testClient(srv).FetchLogs(context.Background(), 1)
	if !isTransient(err) || strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v, want a transient error without the signed URL", err)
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
