// Package delta computes what changed between a failing run and the last green run of
// the same workflow and branch. It does no IO: the cli adapter gathers the Evidence.
// It imports only the standard library and model, so tests need no network.
package delta

import "time"

// DefaultBudgetBytes is half of root's: delta's lists are summaries and not logs.
const DefaultBudgetBytes = 4096

type Config struct {
	BudgetBytes int
}

func Default() Config {
	return Config{BudgetBytes: DefaultBudgetBytes}
}

type RunMeta struct {
	ID        int64
	SHA       string
	Attempt   int
	URL       string
	StartedAt time.Time
}

// JobOutcome is identified by the exact display name, which includes the matrix
// values.
type JobOutcome struct {
	Name       string
	Conclusion string
}

type FileChange struct {
	Path      string
	Additions int
	Deletions int
	Patch     string
}

// Comparison is Capped when the API's limit on listed files was hit, so files may be
// missing.
type Comparison struct {
	AheadBy  int
	BehindBy int
	Files    []FileChange
	Capped   bool
}

// SetupLog is the 'Set up job' step, or the whole job log when the archive has no
// file for the step. The same block is at its head.
type SetupLog struct {
	Job  string
	Text string
}

// Evidence leaves a field nil or empty when the data was not available. The *Note
// fields say why and go into the report as they are.
type Evidence struct {
	Failing RunMeta
	Green   *RunMeta // nil: no green run of this workflow on the branch before the failing one
	Now     time.Time

	Compare     *Comparison // nil: same commit, no green, or comparison degraded
	CompareNote string      // set when Compare degraded (e.g. force-push 404)

	FailingSetup []SetupLog
	GreenSetup   []SetupLog
	EnvNote      string // set when either side's logs were unavailable

	FailingJobs []JobOutcome
	GreenJobs   []JobOutcome
}
