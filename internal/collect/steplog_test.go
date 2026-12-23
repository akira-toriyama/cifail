package collect

import (
	"strings"
	"testing"
	"time"
)

// Each case is a job log written as "second text"; an empty second stands for a line
// without a timestamp. The step ran from second 10 to second 20.
func TestCutStepLog(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  []string
		want []string
	}{
		{
			"other seconds",
			[]string{"09 before", "10 ##[group]Run a", "15 middle", "20 ##[error]boom", "21 after"},
			[]string{"10 ##[group]Run a", "15 middle", "20 ##[error]boom"},
		},
		{
			"steps in the same first and last second",
			[]string{"10 end of the step before", "10 ##[group]Run a", "20 ##[error]boom", "20 Post job cleanup.", "20 cleaned"},
			[]string{"10 ##[group]Run a", "20 ##[error]boom"},
		},
		{
			"a workflow step after the failure",
			[]string{"10 ##[group]Run a", "20 ##[error]boom", "20 detail", "20 ##[group]Run always", "20 x"},
			[]string{"10 ##[group]Run a", "20 ##[error]boom", "20 detail"},
		},
		{
			"an action with steps of its own",
			[]string{"10 ##[group]Run ./action", "15 ##[group]Run inner", "20 ##[group]Run inner 2", "20 ##[error]boom", "20 Cleaning up orphan processes"},
			[]string{"10 ##[group]Run ./action", "15 ##[group]Run inner", "20 ##[group]Run inner 2", "20 ##[error]boom"},
		},
		{
			"a step of the runner's own",
			[]string{"10 Current runner version", "10 ##[error]no such action", "10 ##[group]Run always", "20 x"},
			[]string{"10 Current runner version", "10 ##[error]no such action", "10 ##[group]Run always", "20 x"},
		},
		{
			"lines without a timestamp",
			[]string{" lost", "10 ##[group]Run a", " second line", "20 ##[error]boom", " more", "21 after", " more after"},
			[]string{"10 ##[group]Run a", " second line", "20 ##[error]boom", " more"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cutStepLog("\ufeff"+jobLog(tc.log), second(10), second(20))
			if want := jobLog(tc.want); !ok || strings.TrimPrefix(got, "\ufeff") != want {
				t.Errorf("got ok=%v\n%swant\n%s", ok, got, want)
			}
		})
	}
}

// A node action that crashes writes no error line, and the step before can end with one
// in the same second (continue-on-error).
func TestCutStepLogKeepsAStepWithoutAnErrorLine(t *testing.T) {
	log := jobLog([]string{"10 ##[error]the step before", "10 ##[group]Run a", "10 crash", "10 Post job cleanup."})
	if got, ok := cutStepLog(log, second(10), second(10)); !ok || got != log {
		t.Errorf("got ok=%v\n%swant\n%s", ok, got, log)
	}
}

func TestCutStepLogFindsNothing(t *testing.T) {
	log := jobLog([]string{"09 before", "21 after"})
	for name, times := range map[string][2]time.Time{
		"no line in the step's time": {second(10), second(20)},
		"after the log":              {second(30), second(40)},
		"no start":                   {{}, second(20)},
		"no end":                     {second(10), {}},
	} {
		if got, ok := cutStepLog(log, times[0], times[1]); ok {
			t.Errorf("%s: got %q, want nothing", name, got)
		}
	}
}

func second(s int) time.Time { return time.Date(2026, 12, 21, 6, 31, s, 0, time.UTC) }

func jobLog(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		sec, text, _ := strings.Cut(l, " ")
		if sec != "" {
			b.WriteString("2026-12-21T06:31:" + sec + ".1234567Z ")
		}
		b.WriteString(text + "\n")
	}
	return b.String()
}
