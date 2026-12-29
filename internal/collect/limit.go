package collect

import (
	"fmt"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/extract"
)

const (
	// installationLimit is what GitHub answers when the token of GitHub Actions has spent
	// the hourly quota that all workflows of a repository share. The limit of a person's
	// token names a user ID instead.
	installationLimit = "API rate limit exceeded for installation"
	// exitError is what the runner adds after a command that failed. It gives no reason.
	exitError = "##[error]Process completed with exit code "
	// limitWindow is the length of GitHub's quota window ("Rate limits for the REST API").
	// The window was open when GitHub refused the request, so it ends within this time.
	limitWindow = time.Hour
	// limitReach is how many lines above its error a step can hold the message. The
	// program that was refused can write more after it, such as the rest of the JSON
	// answer: up to 3 lines in the jobs that the README counts.
	limitReach = 6
)

// limitedAt returns when GitHub refused the request that ended a failed step, and false
// for a step that ended in another way. The message alone does not tell: a script can
// warn about the refusal and go on to fail for a reason of its own, as review-gate does.
// So every error has to come from the refusal, up to the first one in the second of the
// last error.
//
// The errors after that one do not count, because a log that cutStepLog returns can hold
// lines of the next step from the same second.
func limitedAt(stepLog string) (time.Time, bool) {
	lines := parseLog(stepLog)
	last := lastIndexFunc(lines, isErrorLine)
	for i, l := range lines {
		if !isErrorLine(l) {
			continue
		}
		if !refusedAbove(lines[:i+1]) {
			break
		}
		if l.sec == lines[last].sec {
			return time.Unix(l.sec, 0), true
		}
	}
	return time.Time{}, false
}

// refusedAbove reports whether the error in the last of lines came from the refusal.
func refusedAbove(lines []logLine) bool {
	last := len(lines) - 1
	for i := last; i >= 0 && i >= last-limitReach; i-- {
		if strings.Contains(lines[i].text, installationLimit) {
			return true
		}
		if isErrorLine(lines[i]) && (i < last || !strings.HasPrefix(lines[i].text, exitError)) {
			return false
		}
	}
	return false
}

// limitedJobs collects the failed jobs of a run that GitHub's API rate limit ended.
type limitedJobs struct {
	names []string
	last  time.Time
}

// add looks at the first failed step only. A step with `if: !cancelled()` runs in a job
// that has already failed, so the limit can end it after the commit has failed the job.
func (l *limitedJobs) add(job string, steps []extract.StepInput) {
	at, ok := limitedAt(steps[0].Log)
	if !ok {
		return
	}
	l.names = append(l.names, fmt.Sprintf("%q", job))
	if at.After(l.last) {
		l.last = at
	}
}

// note is "" when the limit ended no job.
func (l *limitedJobs) note(runID int64) string {
	if len(l.names) == 0 {
		return ""
	}
	jobs := "job"
	if len(l.names) > 1 {
		jobs = "jobs"
	}
	return fmt.Sprintf("%s %s failed on GitHub's API rate limit for GitHub Actions, not on the content of the commit; "+
		"the limit resets by %s, and then `gh run rerun %d --failed` runs the failed jobs again",
		jobs, strings.Join(l.names, ", "), l.last.Add(limitWindow).UTC().Format(time.RFC3339), runID)
}
