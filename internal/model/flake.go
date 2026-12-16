package model

// FlakeVerdict is the JSON `cifail flake` prints. A caller branches on Verdict.
// Confidence is "high" only when the same sha both passed and failed.
type FlakeVerdict struct {
	Verdict     string          `json:"verdict"`    // likely_flaky | insufficient_evidence
	Confidence  string          `json:"confidence"` // high | low
	Run         FlakeRun        `json:"run"`
	FailingJobs []string        `json:"failing_jobs"` // always present ([] not null)
	Evidence    []FlakeEvidence `json:"evidence,omitempty"`
	BaseRate    *FlakeBaseRate  `json:"base_rate,omitempty"`
	// RunsExamined counts the target, its prior attempts, the siblings and the
	// branch window, so a caller can weigh the verdict.
	RunsExamined int         `json:"runs_examined"`
	Window       FlakeWindow `json:"window"`
	Note         string      `json:"note,omitempty"`
}

type FlakeRun struct {
	ID         int64  `json:"id"`
	HeadSHA    string `json:"head_sha"`
	HeadBranch string `json:"head_branch,omitempty"`
	Attempt    int    `json:"run_attempt,omitempty"`
	Workflow   string `json:"workflow,omitempty"`
	HTMLURL    string `json:"html_url"`
}

// FlakeEvidence is one failing job that passed on the same sha. Only this makes a
// verdict likely_flaky.
type FlakeEvidence struct {
	Tier         string `json:"tier"` // same_run_pass_attempt | same_sha_sibling_pass
	JobName      string `json:"job_name"`
	Detail       string `json:"detail"`
	Attempt      int    `json:"attempt,omitempty"`        // same_run_pass_attempt: the passing attempt
	SiblingRunID int64  `json:"sibling_run_id,omitempty"` // same_sha_sibling_pass
	SiblingEvent string `json:"sibling_event,omitempty"`  // same_sha_sibling_pass
	HTMLURL      string `json:"html_url,omitempty"`
}

// FlakeBaseRate is context only: a branch that fails often does not prove that this
// failure is a flake.
type FlakeBaseRate struct {
	Branch   string  `json:"branch"`
	Runs     int     `json:"runs"`
	Failures int     `json:"failures"`
	Rate     float64 `json:"rate"`
	Window   string  `json:"window"`
	Capped   bool    `json:"capped,omitempty"`
}

// FlakeWindow says how much history was examined, and whether it was cut.
type FlakeWindow struct {
	AttemptsExamined   int  `json:"attempts_examined"`
	SiblingsExamined   int  `json:"siblings_examined"`
	BranchRuns         int  `json:"branch_runs"`
	BranchWindowCapped bool `json:"branch_window_capped,omitempty"`
}
