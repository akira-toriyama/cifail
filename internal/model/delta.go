package model

// DeltaReport is the JSON `cifail delta` prints. LastGreen is the field a caller
// branches on first, so without a green run it is an explicit null, where the
// optional blocks are left out. Note says what is missing and why.
type DeltaReport struct {
	Failing    DeltaRun  `json:"failing"`
	LastGreen  *DeltaRun `json:"last_green"` // explicit null when absent
	SameCommit bool      `json:"same_commit"`
	// CommitRange is absent when the runs share a commit, and when they could not
	// be compared.
	CommitRange *DeltaCommitRange `json:"commit_range,omitempty"`
	// Environment is absent when the logs of either run have expired. It carries
	// the drift that git cannot show.
	Environment *DeltaEnvironment `json:"environment,omitempty"`
	Jobs        DeltaJobs         `json:"jobs"`
	Budget      DeltaBudget       `json:"budget"`
	Note        string            `json:"note,omitempty"`
}

type DeltaRun struct {
	Run     int64  `json:"run"`
	SHA     string `json:"sha"`
	Attempt int    `json:"attempt,omitempty"`
	// AgeDays says how stale the baseline is. Only last_green has it.
	AgeDays int    `json:"age_days,omitempty"`
	URL     string `json:"url,omitempty"`
}

// DeltaCommitRange always has its arrays ([] and not null): an empty one is a
// finding.
type DeltaCommitRange struct {
	AheadBy  int `json:"ahead_by"`
	BehindBy int `json:"behind_by"` // >0: rebase/force-push hid history
	// FilesChanged is the number of files LISTED by the compare API; when
	// FilesCapped is true the true count may be higher (API caps at 300).
	FilesChanged    int                   `json:"files_changed"`
	FilesCapped     bool                  `json:"files_capped,omitempty"`
	TopDirs         []string              `json:"top_dirs"` // "dir (N)", largest first
	Lockfiles       []DeltaLockfile       `json:"lockfiles"`
	WorkflowChanges []DeltaWorkflowChange `json:"workflow_changes"`
}

// DeltaLockfile says which lockfile moved and by how many lines. It does not say
// which versions changed: cifail does not parse lockfiles.
type DeltaLockfile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// DeltaWorkflowChange is a changed workflow file, with any `uses:` refs that
// moved in its patch ("owner/repo old→new").
type DeltaWorkflowChange struct {
	Path        string   `json:"path"`
	UsesChanged []string `json:"uses_changed"`
}

// DeltaEnvironment is the drift no text diff can catch: what the runs' 'Set up
// job' logs recorded as the RESOLVED action SHAs and runner image.
type DeltaEnvironment struct {
	Actions []DeltaActionDrift `json:"actions"`
	Runner  *DeltaRunnerDrift  `json:"runner,omitempty"`
}

// DeltaActionDrift compares one action ref's resolved SHA across the two runs.
// A missing side (the run didn't download that action) leaves its SHA empty
// and Drifted false — absence of proof, not proof of drift.
type DeltaActionDrift struct {
	Ref        string `json:"ref"` // as written in the workflow, e.g. "actions/checkout@v4"
	GreenSHA   string `json:"green_sha,omitempty"`
	FailingSHA string `json:"failing_sha,omitempty"`
	Drifted    bool   `json:"drifted"`
}

type DeltaRunnerDrift struct {
	Green   string `json:"green"`
	Failing string `json:"failing"`
	Drifted bool   `json:"drifted"`
}

// DeltaJobs maps the input delta to its observable effect: jobs failing now
// whose same-named job passed in the green run. Always present ([] not null).
type DeltaJobs struct {
	NewlyFailing []string `json:"newly_failing"`
}

// DeltaBudget tells the caller whether the lists are complete.
type DeltaBudget struct {
	LimitBytes   int `json:"limit_bytes"`
	UsedBytes    int `json:"used_bytes"`
	OmittedItems int `json:"omitted_items"`
}
