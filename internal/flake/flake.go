// Package flake decides whether a red run is likely flaky (rerun it) or lacks the
// evidence to say so (debug it). It does no IO: the cli adapter gathers the Evidence.
// It imports only the standard library, model and core, so tests need no network.
package flake

import (
	"cmp"
	"fmt"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
)

const (
	VerdictLikelyFlaky  = "likely_flaky"
	VerdictInsufficient = "insufficient_evidence"

	confidenceHigh = "high"
	confidenceLow  = "low"

	tierSameRunPass    = "same_run_pass_attempt"
	tierSameSHASibling = "same_sha_sibling_pass"
)

// Config bounds the history the cli adapter gathers. Decide does not read it.
type Config struct {
	MaxSiblings  int
	BranchWindow int
}

const (
	DefaultMaxSiblings  = 10
	DefaultBranchWindow = 20
)

func Default() Config {
	return Config{MaxSiblings: DefaultMaxSiblings, BranchWindow: DefaultBranchWindow}
}

// JobConclusion is identified by the exact display name, which includes the matrix
// values: "test (ubuntu-latest, 20)".
type JobConclusion struct {
	Name       string
	Conclusion string
	HTMLURL    string
}

type Attempt struct {
	Number int
	Jobs   []JobConclusion
}

type SiblingRun struct {
	ID int64
	// WorkflowID is compared instead of the name, because two workflows can share a
	// name.
	WorkflowID int64
	Event      string
	Conclusion string
	HTMLURL    string
	Jobs       []JobConclusion
}

type BranchHistory struct {
	Branch   string
	Runs     int
	Failures int
	Window   string
	Capped   bool
}

type Evidence struct {
	RunID      int64
	HeadSHA    string
	HeadBranch string
	// WorkflowID is what siblings are compared by. Workflow is only for the output.
	WorkflowID int64
	Workflow   string
	Event      string
	RunAttempt int
	HTMLURL    string

	TargetJobs    []JobConclusion // latest attempt, every conclusion
	PriorAttempts []Attempt       // attempts 1..RunAttempt-1
	Siblings      []SiblingRun    // same head sha, target run excluded
	Branch        BranchHistory
}

// Decide says likely_flaky only when a failing job passed on the same commit, in a
// prior attempt of this run or in a sibling run. The branch's base rate never changes
// the verdict: a branch that fails often can also be broken.
func Decide(ev Evidence) model.FlakeVerdict {
	// Not nil, so that it renders as [].
	failing := make([]string, 0)
	seen := map[string]bool{}
	for _, j := range ev.TargetJobs {
		if j.Conclusion == "failure" && !seen[j.Name] {
			seen[j.Name] = true
			failing = append(failing, j.Name)
		}
	}

	var evidence []model.FlakeEvidence
	for _, name := range failing {
		for _, att := range ev.PriorAttempts {
			if pj, ok := findPass(att.Jobs, name); ok {
				evidence = append(evidence, model.FlakeEvidence{
					Tier:    tierSameRunPass,
					JobName: name,
					Detail:  fmt.Sprintf("attempt %d passed job %q", att.Number, name),
					Attempt: att.Number,
					HTMLURL: pj.HTMLURL,
				})
				break
			}
		}
		// The event has to match too: push and pull_request runs of one sha can
		// differ, for example in the secrets they get, so a pass in the other one
		// proves nothing.
		for _, sib := range ev.Siblings {
			if sib.WorkflowID != ev.WorkflowID || sib.Event != ev.Event {
				continue
			}
			if pj, ok := findPass(sib.Jobs, name); ok {
				evidence = append(evidence, model.FlakeEvidence{
					Tier:         tierSameSHASibling,
					JobName:      name,
					Detail:       fmt.Sprintf("sibling run %d (%s) passed job %q", sib.ID, sib.Event, name),
					SiblingRunID: sib.ID,
					SiblingEvent: sib.Event,
					HTMLURL:      cmp.Or(pj.HTMLURL, sib.HTMLURL),
				})
				break
			}
		}
	}

	v := model.FlakeVerdict{
		Verdict:    VerdictInsufficient,
		Confidence: confidenceLow,
		Run: model.FlakeRun{
			ID: ev.RunID, HeadSHA: ev.HeadSHA, HeadBranch: ev.HeadBranch,
			Attempt: ev.RunAttempt, Workflow: ev.Workflow, HTMLURL: ev.HTMLURL,
		},
		FailingJobs:  failing,
		Evidence:     evidence,
		RunsExamined: 1 + len(ev.PriorAttempts) + len(ev.Siblings) + ev.Branch.Runs,
		Window: model.FlakeWindow{
			AttemptsExamined:   len(ev.PriorAttempts),
			SiblingsExamined:   len(ev.Siblings),
			BranchRuns:         ev.Branch.Runs,
			BranchWindowCapped: ev.Branch.Capped,
		},
	}

	if len(evidence) > 0 {
		v.Verdict = VerdictLikelyFlaky
		v.Confidence = confidenceHigh
	}

	if ev.Branch.Runs > 0 {
		v.BaseRate = &model.FlakeBaseRate{
			Branch:   ev.Branch.Branch,
			Runs:     ev.Branch.Runs,
			Failures: ev.Branch.Failures,
			Rate:     float64(ev.Branch.Failures) / float64(ev.Branch.Runs),
			Window:   ev.Branch.Window,
			Capped:   ev.Branch.Capped,
		}
	}

	// With no failing job there is no divergence to find, so the note replaces
	// the verdict as the thing to act on.
	if len(failing) == 0 {
		v.Note = noFailingJobNote(ev.TargetJobs)
	}

	return v
}

func noFailingJobNote(jobs []JobConclusion) string {
	if len(jobs) == 0 {
		return "run failed without starting a job (likely a workflow-file syntax error); open html_url"
	}
	for _, j := range jobs {
		if j.Conclusion == "cancelled" {
			return "no job of this run failed, but some were cancelled; `cifail --run <id>` prints why"
		}
	}
	return "run failed with no failing job; open html_url"
}

func findPass(jobs []JobConclusion, name string) (JobConclusion, bool) {
	for _, j := range jobs {
		if j.Name == name && j.Conclusion == "success" {
			return j, true
		}
	}
	return JobConclusion{}, false
}

// ExitCode is 0 for both verdicts, because each is a successful output. The default
// catches an unknown verdict string, which is a bug in cifail.
func ExitCode(v model.FlakeVerdict) core.Code {
	switch v.Verdict {
	case VerdictLikelyFlaky, VerdictInsufficient:
		return core.CodeOK
	default:
		return core.CodeAPI
	}
}
