package cli

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/model"
	"github.com/akira-toriyama/cifail/internal/wait"
)

// verdictText renders a wait verdict as the text `cifail wait` prints by
// default. The JSON forms (--json, --ndjson) carry the same verdict in full;
// the text keeps what a reader acts on:
//
//	line 1   conclusion, run count, elapsed seconds, short sha
//	a block  per run that failed or has not finished, with its URL: under a
//	         red run each failed step's annotations and excerpts, and under
//	         an unfinished one each job that has not finished
//	a line   per remaining conclusion, naming its runs ("success: ci, lint")
//	a line   saying what to do next when the verdict is not terminal
//
// Runs are grouped so a green verdict of any size stays two lines. timeout and maxBlock
// are the --timeout and the --max-block of the call that ended with v.
func verdictText(v model.Verdict, timeout, maxBlock time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %s · %ds · %s\n", v.Conclusion, countRuns(len(v.Runs)), v.ElapsedS, shortSHA(v.SHA))

	var groups []string // conclusions in first-seen order
	names := map[string][]string{}
	for _, r := range v.Runs {
		if runNeedsDetail(r) {
			writeRunDetail(&b, r)
			continue
		}
		key := r.Conclusion
		if _, seen := names[key]; !seen {
			groups = append(groups, key)
		}
		names[key] = append(names[key], r.Name)
	}
	for _, key := range groups {
		fmt.Fprintf(&b, "%s: %s\n", key, strings.Join(countRepeats(names[key]), ", "))
	}

	if v.Budget.OmittedLines > 0 {
		fmt.Fprintf(&b, "budget: %d of %d bytes used, %d log lines omitted (raise --budget-bytes for more)\n",
			v.Budget.UsedBytes, v.Budget.LimitBytes, v.Budget.OmittedLines)
	}
	if v.Note != "" {
		fmt.Fprintf(&b, "note: %s\n", v.Note)
	}
	switch v.Conclusion {
	case "pending":
		b.WriteString("next: not finished within this call; run the same command again to keep waiting\n")
	case "timed_out":
		going := time.Duration(v.UnfinishedS) * time.Second
		fmt.Fprintf(&b, "next: --timeout %s counts from the start of the earliest unfinished run, not from this call, "+
			"and that run has been going for %s; to keep waiting, run the same command with --timeout %s "+
			"(--max-block, now %s, is how long one call waits)\n",
			shortDuration(timeout), shortDuration(going), shortDuration(timeoutThatWaits(going, maxBlock)), shortDuration(maxBlock))
	}
	return b.String()
}

// timeoutThatWaits is a --timeout for a run that has been going for so long. It lets the
// next call wait its whole maxBlock, and leaves the default deadline for the calls after
// it. No flag is not enough: a run can be older than the default already.
func timeoutThatWaits(going, maxBlock time.Duration) time.Duration {
	return (going + maxBlock + wait.DefaultTimeout + time.Minute - 1).Truncate(time.Minute)
}

// shortDuration writes 9m and 1h where Duration.String writes 9m0s and 1h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// runNeedsDetail reports whether a run gets its own block: it has not finished,
// or it finished with anything a reader has to open (every conclusion but the
// three that need no action).
func runNeedsDetail(r model.RunOutcome) bool {
	if r.Status != "completed" {
		return true
	}
	switch r.Conclusion {
	case "success", "skipped", "neutral":
		return false
	}
	return true
}

func writeRunDetail(b *strings.Builder, r model.RunOutcome) {
	state := r.Conclusion
	if r.Status != "completed" {
		state = r.Status
	}
	fmt.Fprintf(b, "%s: %s", state, r.Name)
	if r.Event != "" {
		fmt.Fprintf(b, " (%s)", r.Event)
	}
	if r.HTMLURL != "" {
		fmt.Fprintf(b, " %s", r.HTMLURL)
	}
	b.WriteString("\n")
	for _, j := range r.UnfinishedJobs {
		fmt.Fprintf(b, "  job %q %s\n", j.Name, j.Status)
	}
	for _, j := range r.Jobs {
		for _, s := range j.FailedSteps {
			fmt.Fprintf(b, "  job %q step %d %q", j.Name, s.Number, s.Name)
			if s.OmittedLines > 0 {
				fmt.Fprintf(b, " (%d lines omitted)", s.OmittedLines)
			}
			b.WriteString("\n")
			// A matcher that fires on both of a job's log streams reports each
			// problem twice; the second copy tells the reader nothing.
			seen := map[string]bool{}
			for _, a := range s.Annotations {
				line := fmt.Sprintf("    %s%s: %s\n", a.Level, annotationPlace(a), a.Message)
				if !seen[line] {
					seen[line] = true
					b.WriteString(line)
				}
			}
			for _, e := range s.Excerpts {
				fmt.Fprintf(b, "    log line %d (%s):\n", e.StartLine, e.Reason)
				for _, line := range e.Lines {
					fmt.Fprintf(b, "      %s\n", ansiCSI.ReplaceAllString(line, ""))
				}
			}
		}
	}
}

// ansiCSI matches the colour and cursor sequences runners write into step
// logs. JSON output escapes them; in text they would reach the terminal raw.
var ansiCSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func annotationPlace(a model.Annotation) string {
	if a.Path == "" {
		return ""
	}
	if a.StartLine == 0 {
		return " " + a.Path
	}
	return fmt.Sprintf(" %s:%d", a.Path, a.StartLine)
}

// countRepeats folds repeats into "name ×n": a workflow that several events of one
// commit trigger is several runs with one name.
func countRepeats(names []string) []string {
	count := map[string]int{}
	var order []string
	for _, n := range names {
		if count[n] == 0 {
			order = append(order, n)
		}
		count[n]++
	}
	for i, n := range order {
		if count[n] > 1 {
			order[i] = fmt.Sprintf("%s ×%d", n, count[n])
		}
	}
	return order
}

func countRuns(n int) string {
	if n == 1 {
		return "1 run"
	}
	return fmt.Sprintf("%d runs", n)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
