// Package extract cuts a step log to the lines that fit a byte budget. It does no IO.
// It leans toward the end of the log, where a failure usually shows.
package extract

import (
	"regexp"
	"sort"
	"strings"

	"github.com/akira-toriyama/cifail/internal/model"
)

type Config struct {
	BudgetBytes int // total bytes of log content to keep (across all steps in Extract)
	Context     int // lines of context kept on each side of a matched error line
	Head        int // lines anchored at the start of a step log
	Tail        int // lines anchored at the end of a step log
	Floor       int // minimum head/tail lines reserved before errors compete for budget
}

func Default() Config {
	return Config{BudgetBytes: 8192, Context: 3, Head: 8, Tail: 12, Floor: 3}
}

type StepInput struct {
	Number int
	Name   string
	Log    string
}

type StepOutput struct {
	Number       int
	Name         string
	Excerpts     []model.Excerpt
	OmittedLines int
	UsedBytes    int
}

var tsPrefix = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z\s`)

// Ordered: a run of lines takes the strongest reason among them.
const (
	catNone = iota
	catHead
	catTail
	catMatch
)

// Extract gives the last step the first claim on the budget, because the step that
// ended the run matters most. The output keeps the order of the input.
func Extract(steps []StepInput, cfg Config) ([]StepOutput, model.Budget) {
	outs := make([]StepOutput, len(steps))
	remaining := cfg.BudgetBytes
	for i := len(steps) - 1; i >= 0; i-- {
		out := ExtractStep(steps[i], remaining, cfg)
		remaining -= out.UsedBytes
		if remaining < 0 {
			remaining = 0
		}
		outs[i] = out
	}
	budget := model.Budget{LimitBytes: cfg.BudgetBytes}
	for _, o := range outs {
		budget.UsedBytes += o.UsedBytes
		budget.OmittedLines += o.OmittedLines
	}
	return outs, budget
}

// ExtractStep reserves a few lines at both ends before the errors compete, so that a
// log full of matches still shows where it started and where it ended.
func ExtractStep(step StepInput, budget int, cfg Config) StepOutput {
	lines := splitLog(step.Log)
	n := len(lines)
	out := StepOutput{Number: step.Number, Name: step.Name, Excerpts: []model.Excerpt{}}
	if n == 0 {
		return out
	}

	bytesOf := func(i int) int { return len(lines[i]) + 1 } // +1 for the newline

	total := 0
	for i := range lines {
		total += bytesOf(i)
	}
	if total <= budget {
		out.Excerpts = []model.Excerpt{{StartLine: 1, Reason: "full", Lines: lines}}
		out.UsedBytes = total
		return out
	}

	keep := make([]bool, n)
	cat := make([]int, n)
	used := 0

	add := func(i, c int) {
		if i < 0 || i >= n {
			return
		}
		if !keep[i] {
			if used+bytesOf(i) > budget {
				return
			}
			keep[i] = true
			used += bytesOf(i)
		}
		if c > cat[i] {
			cat[i] = c
		}
	}

	floor := clamp(cfg.Floor, 0, n)
	head := clamp(cfg.Head, floor, n)
	tail := clamp(cfg.Tail, floor, n)

	// 1) The floor at both ends.
	for i := 0; i < floor; i++ {
		add(i, catHead)
	}
	for i := n - floor; i < n; i++ {
		add(i, catTail)
	}

	// 2) Error blocks, the most severe first and the latest first among equals.
	//    Within a block the lines nearest the peak go first, so a block that only
	//    partly fits still shows the error.
	for _, blk := range matchBlocks(lines, cfg.Context) {
		for _, i := range blk.byImportance() {
			add(i, catMatch)
		}
	}

	// 3) What is left widens both ends.
	for i := floor; i < head; i++ {
		add(i, catHead)
	}
	for i := n - tail; i < n-floor; i++ {
		add(i, catTail)
	}

	out.Excerpts = compose(lines, keep, cat)
	out.UsedBytes = used
	for _, k := range keep {
		if !k {
			out.OmittedLines++
		}
	}
	return out
}

type block struct {
	start, end int // [start, end)
	peak       int // index of the highest-severity line in the block
	sev        int // that peak severity
}

func (b block) byImportance() []int {
	idx := make([]int, 0, b.end-b.start)
	for i := b.start; i < b.end; i++ {
		idx = append(idx, i)
	}
	sort.SliceStable(idx, func(x, y int) bool {
		dx, dy := abs(idx[x]-b.peak), abs(idx[y]-b.peak)
		if dx != dy {
			return dx < dy
		}
		return idx[x] > idx[y] // ties: later line first (tail-bias)
	})
	return idx
}

func matchBlocks(lines []string, context int) []block {
	type hit struct{ i, sev int }
	var hits []hit
	for i, l := range lines {
		if s := Severity(l); s > 0 {
			hits = append(hits, hit{i, s})
		}
	}
	if len(hits) == 0 {
		return nil
	}
	n := len(lines)
	var blocks []block
	for _, h := range hits {
		start := clamp(h.i-context, 0, n)
		end := clamp(h.i+context+1, 0, n)
		if k := len(blocks) - 1; k >= 0 && start <= blocks[k].end {
			if end > blocks[k].end {
				blocks[k].end = end
			}
			if h.sev >= blocks[k].sev {
				blocks[k].sev = h.sev
				blocks[k].peak = h.i
			}
			continue
		}
		blocks = append(blocks, block{start: start, end: end, peak: h.i, sev: h.sev})
	}
	sort.SliceStable(blocks, func(a, b int) bool {
		if blocks[a].sev != blocks[b].sev {
			return blocks[a].sev > blocks[b].sev // higher severity first
		}
		return blocks[a].peak > blocks[b].peak // then later first (tail-bias)
	})
	return blocks
}

func compose(lines []string, keep []bool, cat []int) []model.Excerpt {
	excerpts := make([]model.Excerpt, 0) // non-nil so a fully-omitted step serializes [] not null
	i := 0
	for i < len(lines) {
		if !keep[i] {
			i++
			continue
		}
		start := i
		runCat := catNone
		var runLines []string
		for i < len(lines) && keep[i] {
			runLines = append(runLines, lines[i])
			if cat[i] > runCat {
				runCat = cat[i]
			}
			i++
		}
		excerpts = append(excerpts, model.Excerpt{
			StartLine: start + 1,
			Reason:    reasonName(runCat),
			Lines:     runLines,
		})
	}
	return excerpts
}

func reasonName(c int) string {
	switch c {
	case catMatch:
		return "match"
	case catTail:
		return "tail"
	default:
		return "head"
	}
}

// splitLog drops the empty line after a final newline, so it does not count against
// the budget.
func splitLog(s string) []string {
	// GitHub starts some log files with a byte order mark, which would keep
	// tsPrefix from matching the first line.
	s = strings.TrimPrefix(s, "\ufeff")
	if s == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	out := make([]string, len(raw))
	for i, l := range raw {
		out[i] = tsPrefix.ReplaceAllString(l, "")
	}
	return out
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
