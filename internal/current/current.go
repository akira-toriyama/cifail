// Package current decides which runs of one commit count. It is pure and imports
// nothing of cifail, so that gh and wait can share the one rule without importing each
// other.
package current

import "slices"

// Run is what the rule reads of a workflow run.
type Run struct {
	ID         int64
	WorkflowID int64
	Event      string
}

// Of returns the runs of one commit without those that a newer run has replaced, in
// the same order, and leaves runs as it is. A commit keeps every run it ever had: a
// label or an edited title starts a second run of a workflow on the same commit. Of
// the runs that one event started of one workflow, GitHub decides a merge by the
// newest alone, and so does prq, which measured it (docs/design.md §2.2 of prq).
// cifail groups the runs the same way, so that the two do not disagree about one
// commit. Newest is by run id: a re-run keeps its id, so re-running an older run does
// not make it count again. A run with no workflow id replaces nothing and is never
// replaced.
func Of[T any](runs []T, read func(T) Run) []T {
	type source struct {
		workflow int64
		event    string
	}
	newest := map[source]int64{}
	for _, t := range runs {
		r := read(t)
		src := source{r.WorkflowID, r.Event}
		newest[src] = max(newest[src], r.ID)
	}
	return slices.DeleteFunc(slices.Clone(runs), func(t T) bool {
		r := read(t)
		return r.WorkflowID != 0 && r.ID < newest[source{r.WorkflowID, r.Event}]
	})
}
