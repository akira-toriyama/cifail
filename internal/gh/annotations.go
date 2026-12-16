package gh

import (
	"context"
	"fmt"

	"github.com/akira-toriyama/cifail/internal/model"
)

type apiAnnotation struct {
	Path            string `json:"path"`
	StartLine       int    `json:"start_line"`
	EndLine         int    `json:"end_line"`
	AnnotationLevel string `json:"annotation_level"`
	Title           string `json:"title"`
	Message         string `json:"message"`
}

// Annotations can take the job id because a job's check run has the same id. It is
// best-effort and returns nil on any error: most jobs have no annotation, and the
// excerpts stand without one.
func (c *Client) Annotations(ctx context.Context, jobID int64) []model.Annotation {
	var raw []apiAnnotation
	if err := c.getJSON(ctx, c.repoPath(fmt.Sprintf("/check-runs/%d/annotations", jobID)), &raw); err != nil {
		return nil
	}
	out := make([]model.Annotation, 0, len(raw))
	for _, a := range raw {
		out = append(out, model.Annotation{
			Level:     a.AnnotationLevel,
			Message:   a.Message,
			Path:      a.Path,
			StartLine: a.StartLine,
			EndLine:   a.EndLine,
			Title:     a.Title,
		})
	}
	return out
}
