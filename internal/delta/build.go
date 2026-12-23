package delta

import (
	"encoding/json"
	"strings"

	"github.com/akira-toriyama/cifail/internal/model"
)

// Build always returns a report. What is missing (a green run, logs, a comparison) is
// in Note and never an error.
func Build(ev Evidence, cfg Config) model.DeltaReport {
	// The CLI rejects a budget of 0 or less, but used<=limit has to hold for any
	// caller.
	limit := cfg.BudgetBytes
	if limit < 0 {
		limit = 0
	}
	r := model.DeltaReport{
		Failing: model.DeltaRun{Run: ev.Failing.ID, SHA: ev.Failing.SHA, Attempt: ev.Failing.Attempt, URL: ev.Failing.URL},
		Jobs:    model.DeltaJobs{NewlyFailing: []string{}},
		Budget:  model.DeltaBudget{LimitBytes: limit},
	}
	var notes []string
	if ev.CompareNote != "" {
		notes = append(notes, ev.CompareNote)
	}
	if ev.EnvNote != "" {
		notes = append(notes, ev.EnvNote)
	}

	if ev.Green == nil {
		notes = append([]string{"no green run of this workflow found on the branch before the failing run (within log retention); nothing to diff against"}, notes...)
		r.Note = strings.Join(notes, "; ")
		return r
	}

	g := model.DeltaRun{Run: ev.Green.ID, SHA: ev.Green.SHA, URL: ev.Green.URL}
	if !ev.Green.StartedAt.IsZero() && ev.Now.After(ev.Green.StartedAt) {
		g.AgeDays = int(ev.Now.Sub(ev.Green.StartedAt).Hours() / 24)
	}
	r.LastGreen = &g
	r.SameCommit = ev.Green.SHA == ev.Failing.SHA

	// On the same sha git has no answer, so the note points at the environment.
	// Agents misdiagnose this case the most.
	if r.SameCommit {
		notes = append([]string{"failing and last-green runs share the same commit; the change is in the environment (actions, runner, external deps), not the code"}, notes...)
	} else if ev.Compare != nil {
		r.CommitRange = buildCommitRange(ev.Compare)
	}

	r.Environment = buildEnvironment(ev.FailingSetup, ev.GreenSetup)
	r.Jobs.NewlyFailing = newlyFailing(ev.FailingJobs, ev.GreenJobs)

	applyBudget(&r, limit)
	r.Note = strings.Join(notes, "; ")
	return r
}

// buildEnvironment needs both sides: a comparison against nothing would make up
// drift.
func buildEnvironment(failing, green []SetupLog) *model.DeltaEnvironment {
	if len(failing) == 0 || len(green) == 0 {
		return nil
	}
	fActions, fOrder, fRunner := mergeSetups(failing)
	gActions, gOrder, gRunner := mergeSetups(green)

	order := append([]string{}, gOrder...)
	for _, ref := range fOrder {
		if _, ok := gActions[ref]; !ok {
			order = append(order, ref)
		}
	}
	env := &model.DeltaEnvironment{Actions: make([]model.DeltaActionDrift, 0, len(order))}
	for _, ref := range order {
		gs, fs := gActions[ref], fActions[ref]
		env.Actions = append(env.Actions, model.DeltaActionDrift{
			Ref: ref, GreenSHA: gs, FailingSHA: fs,
			// Drift needs proof on both sides; a ref seen on one side only is
			// absence of evidence, not drift.
			Drifted: gs != "" && fs != "" && gs != fs,
		})
	}
	if fRunner != "" && gRunner != "" {
		env.Runner = &model.DeltaRunnerDrift{Green: gRunner, Failing: fRunner, Drifted: gRunner != fRunner}
	}
	return env
}

// mergeSetups keeps the first sighting of a ref: within one run the same ref
// resolves to the same sha.
func mergeSetups(logs []SetupLog) (actions map[string]string, order []string, runner string) {
	actions = map[string]string{}
	for _, l := range logs {
		s := ParseSetup(l.Text)
		for _, a := range s.Actions {
			if _, ok := actions[a.Ref]; !ok {
				actions[a.Ref] = a.SHA
				order = append(order, a.Ref)
			}
		}
		if runner == "" {
			runner = s.Runner
		}
	}
	return actions, order, runner
}

// newlyFailing counts only a pass in the green run. A job that was skipped or
// cancelled there has no pass to regress from.
func newlyFailing(failing, green []JobOutcome) []string {
	passed := map[string]bool{}
	for _, j := range green {
		if j.Conclusion == "success" {
			passed[j.Name] = true
		}
	}
	out := make([]string, 0)
	seen := map[string]bool{}
	for _, j := range failing {
		if j.Conclusion == "failure" && passed[j.Name] && !seen[j.Name] {
			seen[j.Name] = true
			out = append(out, j.Name)
		}
	}
	return out
}

type budget struct {
	limit, used, omitted int
}

func (b *budget) fits(item any) bool {
	n := 64 // unreachable fallback: all our shapes marshal
	if raw, err := json.Marshal(item); err == nil {
		n = len(raw) + 1
	}
	if b.used+n > b.limit {
		b.omitted++
		return false
	}
	b.used += n
	return true
}

// applyBudget keeps the strongest signals first: drifted actions, runner, workflow
// changes, lockfiles, newly failing jobs, top directories, then the actions that did
// not drift. It drops whole items and counts them, so the JSON stays free of
// truncation markers.
func applyBudget(r *model.DeltaReport, limit int) {
	b := &budget{limit: limit}

	var drifted, stable []model.DeltaActionDrift
	if r.Environment != nil {
		for _, a := range r.Environment.Actions {
			if a.Drifted {
				drifted = append(drifted, a)
			} else {
				stable = append(stable, a)
			}
		}
	}

	keptDrifted := make([]model.DeltaActionDrift, 0, len(drifted))
	for _, a := range drifted {
		if b.fits(a) {
			keptDrifted = append(keptDrifted, a)
		}
	}
	if r.Environment != nil && r.Environment.Runner != nil && !b.fits(*r.Environment.Runner) {
		r.Environment.Runner = nil
	}
	if r.CommitRange != nil {
		wf := make([]model.DeltaWorkflowChange, 0, len(r.CommitRange.WorkflowChanges))
		for _, w := range r.CommitRange.WorkflowChanges {
			if b.fits(w) {
				wf = append(wf, w)
			}
		}
		r.CommitRange.WorkflowChanges = wf
		lf := make([]model.DeltaLockfile, 0, len(r.CommitRange.Lockfiles))
		for _, l := range r.CommitRange.Lockfiles {
			if b.fits(l) {
				lf = append(lf, l)
			}
		}
		r.CommitRange.Lockfiles = lf
	}
	nf := make([]string, 0, len(r.Jobs.NewlyFailing))
	for _, j := range r.Jobs.NewlyFailing {
		if b.fits(j) {
			nf = append(nf, j)
		}
	}
	r.Jobs.NewlyFailing = nf
	if r.CommitRange != nil {
		td := make([]string, 0, len(r.CommitRange.TopDirs))
		for _, d := range r.CommitRange.TopDirs {
			if b.fits(d) {
				td = append(td, d)
			}
		}
		r.CommitRange.TopDirs = td
	}
	keptStable := make([]model.DeltaActionDrift, 0, len(stable))
	for _, a := range stable {
		if b.fits(a) {
			keptStable = append(keptStable, a)
		}
	}
	if r.Environment != nil {
		r.Environment.Actions = append(keptDrifted, keptStable...)
	}

	r.Budget = model.DeltaBudget{LimitBytes: limit, UsedBytes: b.used, OmittedItems: b.omitted}
}
