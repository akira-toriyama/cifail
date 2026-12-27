package extract

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// ExtractStep runs Extract on one step, which then has the whole budget to itself.
func ExtractStep(step StepInput, budget int, cfg Config) StepOutput {
	cfg.BudgetBytes = budget
	outs, _ := Extract([]StepInput{step}, cfg)
	return outs[0]
}

func linesOf(o StepOutput) []string {
	var got []string
	for _, e := range o.Excerpts {
		got = append(got, e.Lines...)
	}
	return got
}

func contains(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func TestExtractStep_smallLogKeptWhole(t *testing.T) {
	log := "line one\nline two\nerror: boom\nline four\n"
	out := ExtractStep(StepInput{Number: 1, Name: "test", Log: log}, 8192, Default())
	if out.OmittedLines != 0 {
		t.Fatalf("small log should be kept whole, omitted=%d", out.OmittedLines)
	}
	got := linesOf(out)
	if len(got) != 4 {
		t.Fatalf("want 4 lines, got %d: %v", len(got), got)
	}
	if !contains(got, "error: boom") {
		t.Errorf("kept lines lost the error line: %v", got)
	}
}

func TestExtractStep_keepsErrorOverFiller(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "filler line number %d doing routine work\n", i)
	}
	b.WriteString("panic: nil pointer dereference at main.go:42\n")
	for i := 200; i < 400; i++ {
		fmt.Fprintf(&b, "more filler line %d\n", i)
	}
	out := ExtractStep(StepInput{Number: 1, Name: "test", Log: b.String()}, 512, Default())

	got := linesOf(out)
	if !contains(got, "panic: nil pointer dereference") {
		t.Fatalf("budgeted output dropped the panic line: %v", got)
	}
	if out.OmittedLines == 0 {
		t.Errorf("expected omissions with a 512-byte budget over ~400 lines")
	}
	if out.UsedBytes > 512 {
		t.Errorf("used %d bytes over the 512 budget", out.UsedBytes)
	}
}

func TestExtractStep_tailBias(t *testing.T) {
	// No line matches, so only the two ends can show where the step stopped.
	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "step output line %d\n", i)
	}
	out := ExtractStep(StepInput{Number: 1, Name: "build", Log: b.String()}, 400, Default())
	got := linesOf(out)
	if !contains(got, "step output line 0") {
		t.Errorf("expected the head to be anchored: %v", got)
	}
	if !contains(got, "step output line 299") {
		t.Errorf("expected the tail (last line) to be anchored: %v", got)
	}
}

func TestExtractStep_stripsTimestamps(t *testing.T) {
	log := "2026-07-03T00:00:00.1234567Z Starting the build\n" +
		"2026-07-03T00:00:01.7654321Z error: it broke\n"
	out := ExtractStep(StepInput{Number: 1, Name: "s", Log: log}, 8192, Default())
	got := linesOf(out)
	for _, l := range got {
		if strings.HasPrefix(l, "2026-07-03T") {
			t.Errorf("timestamp was not stripped: %q", l)
		}
	}
	if !contains(got, "error: it broke") {
		t.Errorf("content lost after stripping: %v", got)
	}
}

// Some log files in GitHub's archive start with a byte order mark (cifail run
// 49334474926), in front of the first line's timestamp.
func TestExtractStep_stripsLeadingBOM(t *testing.T) {
	log := "\ufeff2026-12-15T00:00:00.1234567Z ##[group]Run go test\n2026-12-15T00:00:01.1234567Z error: boom\n"
	got := linesOf(ExtractStep(StepInput{Number: 1, Name: "test", Log: log}, 8192, Default()))
	if want := []string{"##[group]Run go test", "error: boom"}; !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

func TestExtractStep_startLinesAre1Based(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	out := ExtractStep(StepInput{Number: 1, Name: "s", Log: b.String()}, 60, Default())
	if len(out.Excerpts) == 0 {
		t.Fatal("expected at least one excerpt")
	}
	if out.Excerpts[0].StartLine != 1 {
		t.Errorf("first excerpt should start at line 1, got %d", out.Excerpts[0].StartLine)
	}
	for _, e := range out.Excerpts {
		if e.StartLine < 1 {
			t.Errorf("excerpt start line must be >= 1, got %d", e.StartLine)
		}
	}
}

func TestExtractStep_emptyLogEmitsEmptyExcerpts(t *testing.T) {
	// collect passes an empty Log when the archive has no file for the step. Excerpts
	// must be [] and not null, or `.excerpts[]` fails in jq.
	out := ExtractStep(StepInput{Number: 1, Name: "s", Log: ""}, 8192, Default())
	if out.Excerpts == nil {
		t.Errorf("empty log left Excerpts nil; want non-nil empty slice")
	}
}

func TestExtractStep_zeroBudgetEmitsEmptyExcerpts(t *testing.T) {
	// The budget is used up before this step. Excerpts must still be [].
	out := ExtractStep(StepInput{Number: 1, Name: "s", Log: "a\nb\nc\n"}, 0, Default())
	if len(out.Excerpts) != 0 {
		t.Fatalf("zero budget should keep nothing, got %d excerpts", len(out.Excerpts))
	}
	if out.Excerpts == nil {
		t.Errorf("zero-budget step left Excerpts nil; want non-nil empty slice")
	}
}

func TestExtract_globalBudgetTailStepFirst(t *testing.T) {
	var early, late strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&early, "early step chatter %d\n", i)
		fmt.Fprintf(&late, "late step chatter %d\n", i)
	}
	late.WriteString("--- FAIL: TestCrucial (0.00s)\n")
	steps := []StepInput{
		{Number: 3, Name: "early", Log: early.String()},
		{Number: 7, Name: "late", Log: late.String()},
	}
	outs, budget := Extract(steps, Config{BudgetBytes: 600, Context: 3, Head: 6, Tail: 8, Floor: 2})
	if len(outs) != 2 {
		t.Fatalf("want 2 step outputs, got %d", len(outs))
	}
	if outs[0].Number != 3 || outs[1].Number != 7 {
		t.Errorf("step order not preserved: %d, %d", outs[0].Number, outs[1].Number)
	}
	if !contains(linesOf(outs[1]), "--- FAIL: TestCrucial") {
		t.Errorf("the last step's failure was starved out of the budget")
	}
	if budget.UsedBytes > 600 {
		t.Errorf("global budget exceeded: %d > 600", budget.UsedBytes)
	}
	if budget.LimitBytes != 600 {
		t.Errorf("budget.LimitBytes = %d, want 600", budget.LimitBytes)
	}
}

// failingLog is longer than the default budget, and its errors alone are too, so a step
// that may spend the whole budget leaves nothing for the others.
func failingLog(step int) string {
	var b strings.Builder
	for i := range 400 {
		fmt.Fprintf(&b, "step %d: error: noise %d\n", step, i)
	}
	fmt.Fprintf(&b, "##[error]step %d broke\n", step)
	for i := range 20 {
		fmt.Fprintf(&b, "step %d: cleanup %d\n", step, i)
	}
	return b.String()
}

func TestExtract_everyFailedStepShowsItsError(t *testing.T) {
	for _, n := range []int{2, 5, 40} {
		steps := make([]StepInput, n)
		for i := range steps {
			steps[i] = StepInput{Number: i, Log: failingLog(i)}
		}
		outs, budget := Extract(steps, Default())
		for i, o := range outs {
			if want := fmt.Sprintf("##[error]step %d broke", i); !slices.Contains(linesOf(o), want) {
				t.Errorf("%d steps: step %d lost %q, kept %q", n, i, want, linesOf(o))
			}
		}
		if budget.UsedBytes > budget.LimitBytes {
			t.Errorf("%d steps: used %d of %d bytes", n, budget.UsedBytes, budget.LimitBytes)
		}
	}
}

func TestExtract_lastStepGetsWhatTheOthersDoNotNeed(t *testing.T) {
	cfg := Default()
	long, short := failingLog(0), "error: boom\n"
	alone, _ := Extract([]StepInput{{Log: long}}, Config{
		BudgetBytes: cfg.BudgetBytes - len(short), Context: cfg.Context, Head: cfg.Head, Tail: cfg.Tail, Floor: cfg.Floor,
	})
	// The empty log is a step that has no file in the archive.
	outs, _ := Extract([]StepInput{{Log: short}, {Log: ""}, {Log: long}}, cfg)
	if got, want := outs[2].UsedBytes, alone[0].UsedBytes; got != want {
		t.Errorf("the last step used %d bytes, want %d: all but the %d of the short step", got, want, len(short))
	}
	if outs[0].OmittedLines != 0 {
		t.Errorf("the short step lost %d lines", outs[0].OmittedLines)
	}
}

func TestExtractStep_cutsAnErrorLongerThanTheBudget(t *testing.T) {
	const budget = 1024
	filler := strings.Repeat("filler line of output\n", 200)
	long := "##[error]the start " + strings.Repeat("あ", 5000) + " the end"
	out := ExtractStep(StepInput{Log: filler + long + "\n" + filler}, budget, Default())

	var got string
	for _, l := range linesOf(out) {
		if strings.HasPrefix(l, "##[error]the start ") {
			got = l
		}
	}
	head, rest, ok := strings.Cut(got, "[... ")
	omitted, tail, ok2 := strings.Cut(rest, " bytes omitted ...]")
	if !ok || !ok2 || !strings.HasSuffix(tail, " the end") {
		t.Fatalf("want the start and the end of the error around a mark, got %q in %q", got, linesOf(out))
	}
	if want := fmt.Sprint(len(long) - len(head) - len(tail)); omitted != want {
		t.Errorf("the mark says %s bytes, want %s", omitted, want)
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut split a character: %q", got)
	}
	if out.UsedBytes > budget {
		t.Errorf("used %d of %d bytes", out.UsedBytes, budget)
	}
	if !slices.Contains(linesOf(out), "filler line of output") {
		t.Errorf("the long line pushed out everything around it")
	}
}

// Without an error to look for, a log of one long line still has to show something.
func TestExtractStep_cutsALongLineWithoutAnError(t *testing.T) {
	got := linesOf(ExtractStep(StepInput{Log: strings.Repeat("x", 9000)}, 8192, Default()))
	if len(got) != 1 || !strings.Contains(got[0], "bytes omitted") {
		t.Errorf("want the one line, cut; got %d lines", len(got))
	}
}

func TestExtractStep_strongestErrorGoesBeforeTheFloor(t *testing.T) {
	long := strings.Repeat("x", 90)
	log := strings.Repeat(long+"\n", 20) + "panic: boom\n" + strings.Repeat(long+"\n", 20)
	if got := linesOf(ExtractStep(StepInput{Log: log}, 100, Default())); !slices.Contains(got, "panic: boom") {
		t.Errorf("the lines at the ends used up the budget: %q", got)
	}
}

func showsText(lines []string) bool {
	return slices.ContainsFunc(lines, func(l string) bool {
		return strings.TrimSpace(ansiCSI.ReplaceAllString(l, "")) != ""
	})
}

// The shape of glyph run 50962523938: more error lines than the budget holds, each with
// a blank line or a color reset next to it, which still fits when the error does not.
func TestExtractStep_keepsNoExcerptOfBlankLinesOnly(t *testing.T) {
	var b strings.Builder
	for i := range 40 {
		fmt.Fprintf(&b, "error: row %d %s\n%s\n", i, strings.Repeat("x", 80), []string{"", "  ", "\x1b[0m"}[i%3])
		b.WriteString(strings.Repeat("a line of output that is too long for the end of the budget\n", 8))
	}
	b.WriteString("##[error]Process completed with exit code 1.\n")
	out := ExtractStep(StepInput{Log: b.String()}, 1280, Default())

	kept, errors := 0, 0
	for _, e := range out.Excerpts {
		kept += len(e.Lines)
		if !showsText(e.Lines) {
			t.Errorf("the excerpt at line %d has no text: %q", e.StartLine, e.Lines)
		}
		for _, l := range e.Lines {
			if Severity(l) > 0 {
				errors++
			}
		}
	}
	if errors < 5 {
		t.Errorf("kept %d error lines, want at least 5: %+v", errors, out.Excerpts)
	}
	if total := len(splitLog(b.String())); kept+out.OmittedLines != total {
		t.Errorf("kept %d and omitted %d of %d lines", kept, out.OmittedLines, total)
	}
}

func TestExtractStep_endsAreTheFirstAndTheLastText(t *testing.T) {
	blank := strings.Repeat("\n", 30)
	log := blank + "the start\n" + strings.Repeat("filler line of output\n", 100) + "the end\n" + blank
	got := linesOf(ExtractStep(StepInput{Log: log}, 400, Default()))
	for _, want := range []string{"the start", "the end"} {
		if !slices.Contains(got, want) {
			t.Errorf("lost %q behind the blank lines: %q", want, got)
		}
	}
}

func TestCutMiddle_neverSplitsACharacter(t *testing.T) {
	line := strings.Repeat("aé漢😀", 50)
	for room := range len(line) {
		got := cutMiddle(line, room)
		if got == line {
			continue // no room for the mark
		}
		if len(got) > room || !utf8.ValidString(got) {
			t.Fatalf("room %d: got %d bytes, %q", room, len(got), got)
		}
	}
}
