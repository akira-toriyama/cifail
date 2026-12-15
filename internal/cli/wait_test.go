package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/spf13/cobra"
)

func TestFinishSilentSkipsStderr(t *testing.T) {
	var buf bytes.Buffer
	old := errOut
	errOut = &buf
	defer func() { errOut = old }()

	code := finish(&core.Error{Code: core.CodeNotConcluded, Silent: true, Msg: "x"})
	if code != 124 {
		t.Errorf("code = %d, want 124", code)
	}
	if buf.Len() != 0 {
		t.Errorf("silent error must not write stderr, got %q", buf.String())
	}
}

func TestFinishNonSilentWritesEnvelope(t *testing.T) {
	var buf bytes.Buffer
	old := errOut
	errOut = &buf
	defer func() { errOut = old }()

	code := finish(&core.Error{Code: core.CodeAPI, Msg: "boom"})
	if code != 3 {
		t.Errorf("code = %d, want 3", code)
	}
	if !strings.Contains(buf.String(), "boom") {
		t.Errorf("want error envelope, got %q", buf.String())
	}
}

func TestRunWaitRejectsBadFlags(t *testing.T) {
	withWaitFlags(t)
	cases := []struct {
		name              string
		budget, ctx       int
		timeout, interval time.Duration
	}{
		{"budget", 0, 0, time.Minute, time.Second},
		{"context", 8192, -1, time.Minute, time.Second},
		{"timeout", 8192, 0, 0, time.Second},
		{"interval", 8192, 0, time.Minute, -time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waitBudget, waitContext, waitTimeout, waitInterval = tc.budget, tc.ctx, tc.timeout, tc.interval
			err := runWait(nil, nil)
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
				t.Fatalf("want usage error, got %v", err)
			}
		})
	}
}

// --run, --pr and --sha each name the target, so two at once is a usage error —
// decided before any network call.
func TestRunWaitRejectsTwoTargets(t *testing.T) {
	cases := []struct {
		name string
		run  int64
		pr   int
		sha  string
	}{
		{"run and pr", 1, 2, ""},
		{"run and sha", 1, 0, "main"},
		{"pr and sha", 0, 2, "main"},
		{"negative run", -1, 0, ""},
		{"negative pr", 0, -1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withWaitFlags(t)
			waitRun, waitPR, waitSHA = tc.run, tc.pr, tc.sha
			err := runWait(nil, nil)
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
				t.Fatalf("want usage error, got %v", err)
			}
		})
	}
}

// A bare number is how a caller guesses "wait on PR 42": the error must name
// the flags, which cobra's own "unknown command" does not.
func TestWaitArgsNamesTheTargetFlags(t *testing.T) {
	if err := waitArgs(nil, nil); err != nil {
		t.Fatalf("no args: %v", err)
	}
	err := waitArgs(nil, []string{"42"})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
		t.Fatalf("want usage error, got %v", err)
	}
	for _, want := range []string{`"42"`, "--pr", "--run", "--sha"} {
		if !strings.Contains(ce.Msg, want) {
			t.Errorf("message %q does not mention %s", ce.Msg, want)
		}
	}
}

type fakeWaitResolver struct {
	calls []string
}

func (f *fakeWaitResolver) Run(_ context.Context, id int64) (gh.RunSummary, error) {
	f.calls = append(f.calls, fmt.Sprintf("run %d", id))
	return gh.RunSummary{ID: id, HeadSHA: "runhead"}, nil
}

func (f *fakeWaitResolver) PullHeadSHA(_ context.Context, pr int) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("pr %d", pr))
	return "prhead", nil
}

func (f *fakeWaitResolver) ResolveCommit(_ context.Context, ref string) (string, error) {
	f.calls = append(f.calls, "commit "+ref)
	return "resolved", nil
}

func TestResolveWaitSHA(t *testing.T) {
	const lower = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	cases := []struct {
		name     string
		run      int64
		pr       int
		sha      string
		want     string
		wantCall string // "" = no API call
	}{
		{"run reports the run's head", 7, 0, "", "runhead", "run 7"},
		{"pr reports the pull request's head", 0, 42, "", "prhead", "pr 42"},
		{"full sha needs no API call", 0, 0, strings.ToUpper(lower), lower, ""},
		{"short sha goes through the commits API", 0, 0, "1c27b08", "resolved", "commit 1c27b08"},
		{"branch goes through the commits API", 0, 0, "wo/topic", "resolved", "commit wo/topic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withWaitFlags(t)
			waitRun, waitPR, waitSHA = tc.run, tc.pr, tc.sha
			f := &fakeWaitResolver{}
			got, err := resolveWaitSHA(context.Background(), f, t.TempDir())
			if err != nil {
				t.Fatalf("resolveWaitSHA: %v", err)
			}
			if got != tc.want {
				t.Errorf("sha = %q, want %q", got, tc.want)
			}
			if call := strings.Join(f.calls, ","); call != tc.wantCall {
				t.Errorf("API calls = %q, want %q", call, tc.wantCall)
			}
		})
	}
}

// gh spells the repository flag -R, and prq's handoff line is `cifail --run <id>
// -R <repo>`: every command that takes --repo takes -R.
func TestRepoFlagHasShorthandR(t *testing.T) {
	root := newRootCmd()
	cmds := map[string]*cobra.Command{"cifail": root}
	for _, name := range []string{"wait", "flake", "delta"} {
		c, _, err := root.Find([]string{name})
		if err != nil {
			t.Fatalf("find %s: %v", name, err)
		}
		cmds[name] = c
	}
	for name, c := range cmds {
		f := c.Flags().ShorthandLookup("R")
		if f == nil || f.Name != "repo" {
			t.Errorf("%s: -R is not the shorthand of --repo", name)
		}
	}
}

// GitHub's head_sha filter matches only the lowercase sha, so a valid uppercase
// one must be accepted AND canonicalized — else it silently reads as no_runs.
func TestNormalizeSHA(t *testing.T) {
	const lower = "1c27b08e9d3a4f5061728394a5b6c7d8e9f00112"
	upper := strings.ToUpper(lower)
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{"lowercase passthrough", lower, lower, true},
		{"uppercase canonicalized", upper, lower, true},
		{"mixed case canonicalized", "1C27b08E9d3a4f5061728394a5b6c7d8e9f00112", lower, true},
		{"short rejected", "1c27b08", "", false},
		{"too long rejected", lower + "a", "", false},
		{"non-hex rejected", "z" + lower[1:], "", false},
		{"empty rejected", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeSHA(tc.in)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("normalizeSHA(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestInterruptOr(t *testing.T) {
	boom := core.APIf("boom")
	// Live ctx: the underlying error passes through untouched.
	if got := interruptOr(context.Background(), boom); !errors.Is(got, boom) {
		t.Errorf("live ctx: got %v, want the original error", got)
	}
	// Cancelled ctx: the error is replaced by a silent 130 interrupt.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := interruptOr(ctx, boom)
	var ce *core.Error
	if !errors.As(got, &ce) || ce.Code != core.CodeInterrupted || !ce.Silent {
		t.Errorf("cancelled ctx: got %v, want a silent CodeInterrupted", got)
	}
}

func TestRealClockSleepCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A minute-long sleep on a cancelled ctx must return ~immediately with the
	// ctx error, not block — this is what makes `wait` interruptible.
	if err := (realClock{}).Sleep(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("Sleep on cancelled ctx = %v, want context.Canceled", err)
	}
}

// withWaitFlags seeds valid wait flags and registers their reset as a t.Cleanup,
// composing teardown through a helper instead of a per-test defer.
func withWaitFlags(t *testing.T) {
	t.Helper()
	resetWaitFlags()
	t.Cleanup(resetWaitFlags)
}

func resetWaitFlags() {
	waitBudget, waitContext = 4096, 3
	waitTimeout, waitInterval = time.Minute, time.Second
	waitSHA, waitRun, waitPR = "", 0, 0
	waitJSON, waitNDJSON = false, false
}
