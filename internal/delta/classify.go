package delta

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/akira-toriyama/cifail/internal/model"
)

var lockfileNames = map[string]bool{
	"go.sum": true, "go.mod": true,
	"package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true,
	"uv.lock": true, "Cargo.lock": true, "Gemfile.lock": true, "composer.lock": true,
}

// usesRe matches a `uses:` key only right after the diff marker and an optional list
// dash, so that a commented-out `# uses:` or a mention inside another value does not
// read as a version bump. One line shows no YAML structure, so a line of a `run: |`
// block that starts with `uses:` still matches.
var usesRe = regexp.MustCompile(`^[+-]\s*(?:-\s+)?uses:\s*['"]?([^\s#'"]+)['"]?`)

func buildCommitRange(cmp *Comparison) *model.DeltaCommitRange {
	cr := &model.DeltaCommitRange{
		AheadBy: cmp.AheadBy, BehindBy: cmp.BehindBy,
		FilesChanged: len(cmp.Files), FilesCapped: cmp.Capped,
		TopDirs:         []string{},
		Lockfiles:       []model.DeltaLockfile{},
		WorkflowChanges: []model.DeltaWorkflowChange{},
	}
	counts := map[string]int{}
	var dirOrder []string
	for _, f := range cmp.Files {
		d := topDir(f.Path)
		if counts[d] == 0 {
			dirOrder = append(dirOrder, d)
		}
		counts[d]++
		if lockfileNames[f.Path[strings.LastIndex(f.Path, "/")+1:]] {
			cr.Lockfiles = append(cr.Lockfiles, model.DeltaLockfile{
				Path: f.Path, Additions: f.Additions, Deletions: f.Deletions,
			})
		}
		if strings.HasPrefix(f.Path, ".github/workflows/") {
			cr.WorkflowChanges = append(cr.WorkflowChanges, model.DeltaWorkflowChange{
				Path: f.Path, UsesChanged: usesChanged(f.Patch),
			})
		}
	}
	sort.SliceStable(dirOrder, func(i, j int) bool {
		if counts[dirOrder[i]] != counts[dirOrder[j]] {
			return counts[dirOrder[i]] > counts[dirOrder[j]]
		}
		return dirOrder[i] < dirOrder[j]
	})
	for _, d := range dirOrder {
		cr.TopDirs = append(cr.TopDirs, fmt.Sprintf("%s (%d)", d, counts[d]))
	}
	return cr
}

func topDir(path string) string {
	parts := strings.Split(path, "/")
	switch len(parts) {
	case 1:
		return "."
	case 2:
		return parts[0]
	default:
		return parts[0] + "/" + parts[1]
	}
}

// usesChanged reports only a ref that has both a removed and an added line. To pair
// anything else would be a guess. An action bumped twice in one patch is reported
// once.
func usesChanged(patch string) []string {
	removed, added := map[string]string{}, map[string]string{}
	var order []string
	for _, line := range strings.Split(patch, "\n") {
		m := usesRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name, ref := splitUses(m[1])
		if strings.HasPrefix(line, "-") {
			if _, ok := removed[name]; !ok {
				removed[name] = ref
			}
			continue
		}
		if _, ok := added[name]; !ok {
			added[name] = ref
			order = append(order, name)
		}
	}
	out := make([]string, 0)
	for _, name := range order {
		if old, ok := removed[name]; ok && old != added[name] {
			out = append(out, fmt.Sprintf("%s %s→%s", name, old, added[name]))
		}
	}
	return out
}

// splitUses returns an empty ref for a local composite action, which has none.
func splitUses(u string) (name, ref string) {
	if i := strings.LastIndex(u, "@"); i >= 0 {
		return u[:i], u[i+1:]
	}
	return u, ""
}
