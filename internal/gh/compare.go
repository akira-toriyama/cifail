package gh

import (
	"context"
	"fmt"
	"net/url"
)

// compareFilesCap is the compare API's own limit on listed files.
const compareFilesCap = 300

// Comparison with BehindBy > 0 means that head lost commits base had: a rebase or a
// force-push. Capped means that files may be missing from the list.
type Comparison struct {
	AheadBy      int
	BehindBy     int
	TotalCommits int
	Files        []ComparedFile
	Capped       bool
}

// ComparedFile has no Patch for a large or binary file: the API leaves it out.
type ComparedFile struct {
	Path      string
	Additions int
	Deletions int
	Patch     string
}

type apiCompareFile struct {
	Filename  string `json:"filename"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

type apiComparison struct {
	AheadBy      int              `json:"ahead_by"`
	BehindBy     int              `json:"behind_by"`
	TotalCommits int              `json:"total_commits"`
	Files        []apiCompareFile `json:"files"`
}

func (c *Client) CompareCommits(ctx context.Context, base, head string) (Comparison, error) {
	path := c.repoPath(fmt.Sprintf("/compare/%s...%s", url.PathEscape(base), url.PathEscape(head)))
	var cmp apiComparison
	if err := c.getJSON(ctx, path, &cmp); err != nil {
		return Comparison{}, err
	}
	out := Comparison{
		AheadBy: cmp.AheadBy, BehindBy: cmp.BehindBy, TotalCommits: cmp.TotalCommits,
		Files:  make([]ComparedFile, 0, len(cmp.Files)),
		Capped: len(cmp.Files) >= compareFilesCap,
	}
	for _, f := range cmp.Files {
		out.Files = append(out.Files, ComparedFile{
			Path: f.Filename, Additions: f.Additions, Deletions: f.Deletions, Patch: f.Patch,
		})
	}
	return out, nil
}
