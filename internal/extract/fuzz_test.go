package extract

import (
	"slices"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/model"
)

// minShare is enough for the mark of a cut line and a byte on each side of it.
const minShare = 64

// A pull request from a fork can put any bytes in a CI log.
func FuzzExtract(f *testing.F) {
	f.Add([]byte("2026-07-03T00:00:00.0000000Z --- FAIL: TestX\ncontext line\n##[error]boom\n"), 64, 2, 1)
	f.Add([]byte(""), 0, 0, 0)
	f.Add([]byte("no trailing newline"), 8192, 3, 1)
	f.Add([]byte("\n\n\n"), 4, 1, 2)
	f.Add([]byte(strings.Repeat("\n", 40)+"text\n"+strings.Repeat("\n", 40)), 64, 3, 1)
	f.Add([]byte("panic: nil deref\ngoroutine 1\n"), 40, 5, 3)
	f.Add([]byte("##[error]"+strings.Repeat("漢", 200)+"\n"+strings.Repeat("error: x\n", 100)), 300, 3, 4)

	f.Fuzz(func(t *testing.T, raw []byte, budget, context, steps int) {
		// The CLI rejects values outside this range.
		budget = boundedInt(budget, 0, 1<<16)
		context = boundedInt(context, 0, 64)
		steps = boundedInt(steps, 1, 8)
		cfg := Default()
		cfg.BudgetBytes = budget
		cfg.Context = context

		var in []StepInput
		for i := range steps {
			in = append(in, StepInput{Number: i, Name: "s", Log: string(raw[len(raw)*i/steps : len(raw)*(i+1)/steps])})
		}
		outs, agg := Extract(in, cfg)

		if agg.UsedBytes > budget {
			t.Fatalf("aggregate UsedBytes %d > budget %d", agg.UsedBytes, budget)
		}
		if agg.UsedBytes < 0 || agg.OmittedLines < 0 {
			t.Fatalf("negative budget accounting: %+v", agg)
		}
		used, omitted := 0, 0
		for i, o := range outs {
			checkStep(t, splitLog(in[i].Log), o, budget/steps)
			used += o.UsedBytes
			omitted += o.OmittedLines
		}
		if used != agg.UsedBytes || omitted != agg.OmittedLines {
			t.Fatalf("aggregate %+v, but the steps sum to %d bytes, %d omitted lines", agg, used, omitted)
		}
	})
}

func checkStep(t *testing.T, lines []string, o StepOutput, share int) {
	t.Helper()
	n := len(lines)
	kept, keptBytes, prevEnd := 0, 0, 0
	for _, e := range o.Excerpts {
		if e.StartLine < 1 || e.StartLine > n {
			t.Fatalf("excerpt StartLine %d out of [1,%d] (n=%d)", e.StartLine, n, n)
		}
		if e.StartLine <= prevEnd {
			t.Fatalf("excerpts out of order/overlap: StartLine %d <= prev end %d", e.StartLine, prevEnd)
		}
		if len(e.Lines) == 0 {
			t.Fatalf("empty excerpt block at StartLine %d", e.StartLine)
		}
		if e.Reason != "full" && !showsText(e.Lines) {
			t.Fatalf("the excerpt at StartLine %d has only blank lines", e.StartLine)
		}
		for i, ln := range e.Lines {
			keptBytes += len(ln) + 1
			if whole := lines[e.StartLine-1+i]; ln != whole && (len(ln) >= len(whole) || !strings.Contains(ln, " bytes omitted ...]")) {
				t.Fatalf("line %d is %q, neither whole nor cut from %q", e.StartLine+i, ln, whole)
			}
		}
		kept += len(e.Lines)
		prevEnd = e.StartLine + len(e.Lines) - 1
	}
	if kept+o.OmittedLines != n {
		t.Fatalf("kept %d + omitted %d != total %d", kept, o.OmittedLines, n)
	}
	if o.UsedBytes != keptBytes {
		t.Fatalf("UsedBytes %d != summed kept bytes %d", o.UsedBytes, keptBytes)
	}
	if share < minShare || !showsText(lines) {
		return
	}
	if kept == 0 {
		t.Fatalf("a step of %d lines, some with text, kept none with a share of %d bytes", n, share)
	}
	hasError := slices.ContainsFunc(lines, func(l string) bool { return Severity(l) > 0 })
	showsError := slices.ContainsFunc(o.Excerpts, func(e model.Excerpt) bool { return e.Reason == "match" || e.Reason == "full" })
	if hasError && !showsError {
		t.Fatalf("a step with an error kept no error line")
	}
}

func boundedInt(v, lo, hi int) int {
	if hi <= lo {
		return lo
	}
	span := hi - lo + 1
	m := v % span
	if m < 0 {
		m += span
	}
	return lo + m
}
