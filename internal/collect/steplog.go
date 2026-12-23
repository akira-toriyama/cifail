package collect

import (
	"slices"
	"strings"
	"time"
)

// logLine is a line of a job log. A line without a timestamp of its own has the second
// of the line before it.
type logLine struct {
	raw  string
	text string // without the timestamp
	sec  int64
}

// cutStepLog returns the lines of a job log that a failed step wrote, found by the
// times GitHub gives for the step. ok is false when that finds no line.
//
// The times are whole seconds, so the lines of other steps that ran in the step's first
// or last second match too. Two cuts take most of them away: in the first second, what
// comes before a line that starts a step; in the last second, what follows such a line
// after the step's last error. A step of the runner's own, such as "Set up job", starts
// with another line, so neither cut takes an error line away.
//
// Measured 2026-12-23 on the 33 failed steps whose archive had a file per step: no line
// of the steps (104112) was lost, and 616 lines of other steps stayed, against 4398 with
// the times alone.
func cutStepLog(jobLog string, started, completed time.Time) (log string, ok bool) {
	if started.IsZero() || completed.IsZero() {
		return "", false
	}
	first, last := started.Unix(), completed.Unix()

	lines := parseLog(jobLog)
	from := slices.IndexFunc(lines, func(l logLine) bool { return l.sec >= first })
	to := lastIndexFunc(lines, func(l logLine) bool { return l.sec <= last })
	if from < 0 || to < from {
		return "", false
	}
	lines = lines[from : to+1]

	for i, l := range lines {
		if l.sec != first || isErrorLine(l) {
			break
		}
		if strings.HasPrefix(l.text, "##[group]Run ") {
			lines = lines[i:]
			break
		}
	}
	// A node or docker action can fail without an error line. An error with no start of a
	// step above it can then belong to the step before, and says nothing about the end.
	if e := lastIndexFunc(lines, isErrorLine); e >= 0 && slices.ContainsFunc(lines[:e], startsStep) {
		next := slices.IndexFunc(lines[e:], func(l logLine) bool { return l.sec == last && startsStep(l) })
		if next >= 0 {
			lines = lines[:e+next]
		}
	}

	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.raw)
	}
	return b.String(), true
}

func parseLog(log string) []logLine {
	var lines []logLine
	var sec int64
	for raw := range strings.Lines(log) {
		text := strings.TrimPrefix(raw, "\ufeff") // the log starts with a byte order mark
		if ts, rest, found := strings.Cut(text, " "); found {
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				sec, text = t.Unix(), rest
			}
		}
		lines = append(lines, logLine{raw: raw, text: strings.TrimRight(text, "\r\n"), sec: sec})
	}
	return lines
}

func isErrorLine(l logLine) bool { return strings.HasPrefix(l.text, "##[error]") }

// startsStep knows the first line of a step of the workflow, of a post step and of
// "Complete job". An action made of steps repeats the first of the three inside itself.
func startsStep(l logLine) bool {
	return strings.HasPrefix(l.text, "##[group]Run ") ||
		l.text == "Post job cleanup." || l.text == "Cleaning up orphan processes"
}

func lastIndexFunc(lines []logLine, f func(logLine) bool) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if f(lines[i]) {
			return i
		}
	}
	return -1
}
