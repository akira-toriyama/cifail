// Package model holds cifail's JSON output shapes. It imports only the standard
// library, so every layer can share it.
package model

import "time"

type Result struct {
	Run    Run    `json:"run"`
	Jobs   []Job  `json:"jobs"`
	Budget Budget `json:"budget"`
	// Note explains what the excerpts cannot, such as a failed run with no failing
	// job.
	Note string `json:"note,omitempty"`
}

type Run struct {
	ID int64 `json:"id"`
	// WorkflowID is what `delta` finds the last green run by. A name can change,
	// the id cannot.
	WorkflowID int64  `json:"workflow_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status"`     // completed, or e.g. queued for a run that has not finished
	Conclusion string `json:"conclusion"` // e.g. failure, and empty for a run that has not finished
	Event      string `json:"event,omitempty"`
	HeadBranch string `json:"head_branch,omitempty"`
	HeadSHA    string `json:"head_sha"`
	Attempt    int    `json:"run_attempt,omitempty"`
	HTMLURL    string `json:"html_url"`
	// CreatedAt is what `delta` looks for an earlier green run by. It is not output.
	CreatedAt time.Time `json:"-"`
}

type Job struct {
	ID          int64        `json:"id"`
	Name        string       `json:"name"`
	Conclusion  string       `json:"conclusion"`
	HTMLURL     string       `json:"html_url,omitempty"`
	FailedSteps []FailedStep `json:"failed_steps"`
}

type FailedStep struct {
	Number      int          `json:"number"`
	Name        string       `json:"name"`
	Annotations []Annotation `json:"annotations,omitempty"`
	Excerpts    []Excerpt    `json:"excerpts"`
	// OmittedLines is 0 when the whole step log is present.
	OmittedLines int `json:"omitted_lines,omitempty"`
}

// Annotation exists only where a problem matcher fired, so it supplements the
// excerpts and cannot replace them.
type Annotation struct {
	Level     string `json:"level"` // failure | warning | notice
	Message   string `json:"message"`
	Path      string `json:"path,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Title     string `json:"title,omitempty"`
}

// Excerpt is one contiguous block of log lines. Between two blocks, lines were left
// out.
type Excerpt struct {
	// StartLine is 1-based in the full step log.
	StartLine int `json:"start_line"`
	// Reason is "full", "head", "tail" or "match" (an error line and its context).
	Reason string   `json:"reason"`
	Lines  []string `json:"lines"`
}

// Budget tells the caller whether the output is complete.
type Budget struct {
	LimitBytes   int `json:"limit_bytes"`
	UsedBytes    int `json:"used_bytes"`
	OmittedLines int `json:"omitted_lines"` // total across all steps
}

// Verdict is the JSON `cifail wait` prints. Status is completed or in_progress.
// Conclusion is success, failure, cancelled, missing_checks, pending, timed_out or
// no_runs: the exit code and the decision to resume come from it.
type Verdict struct {
	SHA        string       `json:"sha"`
	Status     string       `json:"status"`
	Conclusion string       `json:"conclusion"`
	ElapsedS   int          `json:"elapsed_s"`
	Runs       []RunOutcome `json:"runs"`
	// MissingChecks names the checks that the base branch of the pull request requires and
	// that nothing has reported on the commit. It is there only when the runs give nothing
	// more to wait for, with the conclusion missing_checks or, before it is known that they
	// do not come, pending.
	MissingChecks []string `json:"missing_checks,omitempty"`
	Budget        Budget   `json:"budget"`
	Note          string   `json:"note,omitempty"`
	// UnfinishedS is how long the earliest unfinished run has been going: what --timeout
	// is held against. ElapsedS can be longer, because it counts finished runs too. It is
	// not output.
	UnfinishedS int `json:"-"`
}

// RunOutcome has Jobs only for a failing run.
//
// Unlisted marks a run known only through its check suite: the run list did not
// return it, so it has no id (0), no name of its own and no logs, and HTMLURL
// opens the commit's checks page instead of the run.
type RunOutcome struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Event      string `json:"event,omitempty"`
	HTMLURL    string `json:"html_url,omitempty"`
	Unlisted   bool   `json:"unlisted,omitempty"`
	// InsteadOf is there for a run that `wait --follow` took in the place of a cancelled
	// one: the id of the cancelled run. SHA is then the commit of this run, which is not
	// the commit of the verdict.
	InsteadOf int64  `json:"instead_of,omitempty"`
	SHA       string `json:"sha,omitempty"`
	Jobs      []Job  `json:"jobs,omitempty"`
	// UnfinishedJobs is there for a run that has not finished, once GitHub has
	// listed the jobs of the run: nil means that it was not asked or did not
	// answer, and an empty list that no job it lists is unfinished. The tag is
	// omitzero and not omitempty, so that the empty list is printed as [].
	UnfinishedJobs []UnfinishedJob `json:"unfinished_jobs,omitzero"`
}

// UnfinishedJob is a job that GitHub lists for a run and that has not completed.
// GitHub lists a job that waits for another through `needs` only after that one
// has finished, so a run can have more jobs to go than it has of these.
type UnfinishedJob struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"` // e.g. queued, in_progress
	HTMLURL string `json:"html_url,omitempty"`
}
