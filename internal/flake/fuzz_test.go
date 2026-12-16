package flake

import "testing"

func boundedInt(n, max int) int {
	if n < 0 {
		n = -n
	}
	// -math.MinInt is still negative.
	if n < 0 {
		n = 0
	}
	return n % (max + 1)
}

func fuzzEvidence(nJobs, nAttempts, nSiblings, branchRuns, branchFailures int, workflow, event string) Evidence {
	nJobs = boundedInt(nJobs, 8)
	nAttempts = boundedInt(nAttempts, 6)
	nSiblings = boundedInt(nSiblings, 6)
	runs := boundedInt(branchRuns, 100)
	failures := 0
	if runs > 0 {
		failures = boundedInt(branchFailures, runs) // <= runs, so rate stays in [0,1]
	}

	names := make([]string, nJobs)
	target := make([]JobConclusion, nJobs)
	for i := range names {
		names[i] = "job-" + string(rune('a'+i))
		concl := "failure"
		if i%3 == 0 {
			concl = "success"
		}
		target[i] = JobConclusion{Name: names[i], Conclusion: concl}
	}

	attempts := make([]Attempt, nAttempts)
	for a := range attempts {
		jobs := make([]JobConclusion, nJobs)
		for i := range names {
			concl := "failure"
			if (a+i)%2 == 0 {
				concl = "success"
			}
			jobs[i] = JobConclusion{Name: names[i], Conclusion: concl}
		}
		attempts[a] = Attempt{Number: a + 1, Jobs: jobs}
	}

	siblings := make([]SiblingRun, nSiblings)
	for s := range siblings {
		jobs := make([]JobConclusion, nJobs)
		for i := range names {
			concl := "failure"
			if (s+i)%2 == 1 {
				concl = "success"
			}
			jobs[i] = JobConclusion{Name: names[i], Conclusion: concl}
		}
		// Half of the siblings belong to another workflow, to cover both sides of the
		// comparison in Decide.
		wfid := int64(1)
		if s%2 == 0 {
			wfid = 2
		}
		siblings[s] = SiblingRun{ID: int64(s + 1), WorkflowID: wfid, Event: event, Jobs: jobs}
	}

	return Evidence{
		RunID: 1, HeadSHA: "sha", WorkflowID: 1, Workflow: workflow, Event: event, RunAttempt: nAttempts + 1,
		TargetJobs:    target,
		PriorAttempts: attempts,
		Siblings:      siblings,
		Branch:        BranchHistory{Branch: "main", Runs: runs, Failures: failures},
	}
}

func FuzzDecide(f *testing.F) {
	f.Add(1, 1, 1, 20, 3, "CI", "push")
	f.Add(0, 0, 0, 0, 0, "", "")
	f.Add(5, 3, 4, 50, 10, "CI", "pull_request")
	f.Add(8, 6, 6, 100, 100, "CI", "push")
	f.Fuzz(func(t *testing.T, nJobs, nAttempts, nSiblings, branchRuns, branchFailures int, workflow, event string) {
		ev := fuzzEvidence(nJobs, nAttempts, nSiblings, branchRuns, branchFailures, workflow, event)
		v := Decide(ev) // must never panic

		if (len(v.Evidence) > 0) != (v.Verdict == VerdictLikelyFlaky) {
			t.Fatalf("honesty gate violated: evidence=%d verdict=%q", len(v.Evidence), v.Verdict)
		}
		wantHigh := v.Verdict == VerdictLikelyFlaky
		if (v.Confidence == "high") != wantHigh {
			t.Fatalf("confidence %q does not match verdict %q", v.Confidence, v.Verdict)
		}
		if want := 1 + len(ev.PriorAttempts) + len(ev.Siblings) + ev.Branch.Runs; v.RunsExamined != want {
			t.Fatalf("runs_examined = %d, want %d", v.RunsExamined, want)
		}
		if v.BaseRate != nil && (v.BaseRate.Rate < 0 || v.BaseRate.Rate > 1) {
			t.Fatalf("base_rate.rate = %v, out of [0,1]", v.BaseRate.Rate)
		}
		if v.FailingJobs == nil {
			t.Fatalf("failing_jobs must be non-nil")
		}
		failing := map[string]bool{}
		for _, j := range ev.TargetJobs {
			if j.Conclusion == "failure" {
				failing[j.Name] = true
			}
		}
		for _, e := range v.Evidence {
			if !failing[e.JobName] {
				t.Fatalf("evidence cites non-failing job %q", e.JobName)
			}
		}
	})
}
