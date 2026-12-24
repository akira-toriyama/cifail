// Package extract cuts a step log to the lines that fit a byte budget. It does no IO.
// It leans toward the end of the log, where a failure usually shows.
package extract

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/akira-toriyama/cifail/internal/model"
)

type Config struct {
	BudgetBytes int // total bytes of log content to keep (across all steps in Extract)
	StepBytes   int // bytes Extract sets aside for each step before the last step takes the rest
	Context     int // lines of context kept on each side of a matched error line
	Head        int // lines anchored at the start of a step log
	Tail        int // lines anchored at the end of a step log
	Floor       int // minimum head/tail lines reserved before errors compete for budget
}

// Default's StepBytes lets a `go test` step show both the name and the message of a
// failed test. Measured 2026-12-23 on glyph runs 50962523938, 50719085817 and
// 50589132835, with five failed steps each: 1024 lost one of the two, 1152 did not.
func Default() Config {
	return Config{BudgetBytes: 8192, StepBytes: 1280, Context: 3, Head: 8, Tail: 12, Floor: 3}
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

// Extract sets a share of the budget aside for every step, so that no failed step goes
// without an excerpt. The last step has the first claim on the rest, because the step
// that ended the run matters most. The output keeps the order of the input.
func Extract(steps []StepInput, cfg Config) ([]StepOutput, model.Budget) {
	logs := make([][]string, len(steps))
	for i, s := range steps {
		logs[i] = splitLog(s.Log)
	}
	shares, held := stepShares(logs, cfg)

	outs := make([]StepOutput, len(steps))
	remaining := cfg.BudgetBytes
	for i := len(steps) - 1; i >= 0; i-- {
		held -= shares[i] // what is still held is for the steps before this one
		outs[i] = extractLines(steps[i], logs[i], remaining-held, cfg)
		remaining -= outs[i].UsedBytes
	}
	budget := model.Budget{LimitBytes: cfg.BudgetBytes}
	for _, o := range outs {
		budget.UsedBytes += o.UsedBytes
		budget.OmittedLines += o.OmittedLines
	}
	return outs, budget
}

// stepShares returns the bytes set aside for each step, and their sum. A step holds no
// more than its log needs, and the sum never exceeds the budget.
func stepShares(logs [][]string, cfg Config) ([]int, int) {
	withLog := 0
	for _, lines := range logs {
		if len(lines) > 0 {
			withLog++
		}
	}
	shares := make([]int, len(logs))
	sum := 0
	for i, lines := range logs {
		if len(lines) > 0 {
			shares[i] = min(cfg.StepBytes, cfg.BudgetBytes/withLog, sizeOf(lines))
			sum += shares[i]
		}
	}
	return shares, sum
}

func ExtractStep(step StepInput, budget int, cfg Config) StepOutput {
	return extractLines(step, splitLog(step.Log), budget, cfg)
}

// extractLines reserves a few lines at both ends before the errors compete, so that a
// log full of matches still shows where it started and where it ended. Only the
// strongest error goes before them.
func extractLines(step StepInput, lines []string, budget int, cfg Config) StepOutput {
	n := len(lines)
	out := StepOutput{Number: step.Number, Name: step.Name, Excerpts: []model.Excerpt{}}
	if n == 0 {
		return out
	}

	if total := sizeOf(lines); total <= budget {
		out.Excerpts = []model.Excerpt{{StartLine: 1, Reason: "full", Lines: lines}}
		out.UsedBytes = total
		return out
	}

	// The blocks come from the whole lines: a cut can drop the word that matched.
	blocks := matchBlocks(lines, cfg.Context)
	lines = cutLongLines(lines, budget)
	bytesOf := func(i int) int { return len(lines[i]) + 1 } // +1 for the newline

	// The ends are the first and the last line with text: blank lines there do not show
	// how the step started or ended.
	first := max(slices.IndexFunc(lines, hasText), 0)
	end := n
	for end > first && !hasText(lines[end-1]) {
		end--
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

	// 1) The strongest error, then the floor at both ends.
	if len(blocks) > 0 {
		add(blocks[0].peak, catMatch)
	}
	for i := first; i < first+floor; i++ {
		add(i, catHead)
	}
	for i := end - floor; i < end; i++ {
		add(i, catTail)
	}

	// 2) Error blocks, the most severe first and the latest first among equals.
	//    Within a block the lines nearest the peak go first, so a block that only
	//    partly fits still shows the error.
	for _, blk := range blocks {
		for _, i := range blk.byImportance() {
			add(i, catMatch)
		}
	}

	// 3) What is left widens both ends.
	for i := first + floor; i < first+head; i++ {
		add(i, catHead)
	}
	for i := end - tail; i < end-floor; i++ {
		add(i, catTail)
	}

	out.Excerpts = compose(lines, keep, cat)
	out.OmittedLines = n
	for _, e := range out.Excerpts {
		out.UsedBytes += sizeOf(e.Lines)
		out.OmittedLines -= len(e.Lines)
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

// compose leaves out a run of blank lines only. A blank line costs one byte, so it still
// fits when the error next to it does not, and without that error it shows nothing.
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
		if !slices.ContainsFunc(runLines, hasText) {
			continue
		}
		excerpts = append(excerpts, model.Excerpt{
			StartLine: start + 1,
			Reason:    reasonName(runCat),
			Lines:     runLines,
		})
	}
	return excerpts
}

// hasText is false for a line that shows nothing, such as one that only resets a color.
func hasText(line string) bool {
	return strings.TrimSpace(ansiCSI.ReplaceAllString(line, "")) != ""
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

func sizeOf(lines []string) int {
	total := 0
	for _, l := range lines {
		total += len(l) + 1 // +1 for the newline
	}
	return total
}

// minCutBytes keeps a cut line readable when the budget is small.
const minCutBytes = 256

// cutLongLines shortens each line that is longer than the whole budget, which could
// not be kept otherwise. It cuts to a part of the budget, so that the line does not
// push out everything around it.
func cutLongLines(lines []string, budget int) []string {
	room := min(max(budget/4, minCutBytes), budget) - 1 // -1 for the newline
	out := slices.Clone(lines)
	for i, l := range lines {
		if len(l)+1 > budget {
			out[i] = cutMiddle(l, room)
		}
	}
	return out
}

// cutMiddle keeps the start and the end of a line in at most room bytes and never
// splits a UTF-8 character. It returns the line unchanged when the mark leaves no room
// for them.
func cutMiddle(line string, room int) string {
	const mark = "[... %d bytes omitted ...]"
	side := (room - len(fmt.Sprintf(mark, len(line)))) / 2
	if side < 1 {
		return line
	}
	head, tail := side, len(line)-side
	for head > 0 && !utf8.RuneStart(line[head]) {
		head--
	}
	for tail < len(line) && !utf8.RuneStart(line[tail]) {
		tail++
	}
	return line[:head] + fmt.Sprintf(mark, tail-head) + line[tail:]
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
