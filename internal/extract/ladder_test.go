package extract

import (
	"slices"
	"strings"
	"testing"
)

func TestSeverity_ranksBySeverity(t *testing.T) {
	panicLine := "panic: runtime error: invalid memory address"
	failLine := "--- FAIL: TestBudget (0.00s)"
	errLine := "error: something went wrong"
	warnLine := "warning: this API is deprecated"
	plainLine := "==> running the build now"

	if Severity(panicLine) <= Severity(failLine) {
		t.Errorf("panic (%d) should outrank FAIL (%d)", Severity(panicLine), Severity(failLine))
	}
	if Severity(failLine) <= Severity(errLine) {
		t.Errorf("FAIL (%d) should outrank error (%d)", Severity(failLine), Severity(errLine))
	}
	if Severity(errLine) <= Severity(warnLine) {
		t.Errorf("error (%d) should outrank warning (%d)", Severity(errLine), Severity(warnLine))
	}
	if Severity(warnLine) <= Severity(plainLine) {
		t.Errorf("warning (%d) should outrank plain (%d)", Severity(warnLine), Severity(plainLine))
	}
	if Severity(plainLine) != 0 {
		t.Errorf("plain line should score 0, got %d", Severity(plainLine))
	}
}

func TestSeverity_knownErrorForms(t *testing.T) {
	matched := []string{
		"##[error]Process completed with exit code 1.",
		"--- FAIL: TestFoo/case_2 (0.01s)",
		"panic: assignment to entry in nil map",
		"FAILED tests/test_login.py::test_ok - AssertionError",
		"Error: Cannot find module 'react'",
		"fatal: not a git repository",
		"src/main.go:42: undefined: doThing",
		"✘ 3 tests failed",
		"go: cannot find main module",
	}
	for _, line := range matched {
		if Severity(line) == 0 {
			t.Errorf("expected a nonzero severity for %q", line)
		}
	}
}

func TestSeverity_ignoresBenignLines(t *testing.T) {
	benign := []string{
		"Downloading dependencies...",
		"Run actions/checkout@v4",
		"go: downloading github.com/spf13/cobra v1.10.2",
		"ok  \tgithub.com/akira-toriyama/cifail/internal/extract\t0.2s",
		"  Compiling thiserror v2.0.17",
		"    werror      : true",
	}
	for _, line := range benign {
		if Severity(line) != 0 {
			t.Errorf("expected zero severity for benign line %q, got %d", line, Severity(line))
		}
	}
}

// Each line has to rank like the plain word it holds. rustc colors `error` this way,
// and the runner keeps the bytes.
var decoratedErrors = []struct{ line, plain string }{
	{"TypeError: x is not a function", "error: x"},
	{"AssertionError: 1 != 2", "error: x"},
	{"ValueError: invalid literal for int()", "error: x"},
	{"java.lang.NullPointerException: boom", "exception: x"},
	{"terminate called after throwing an instance of 'std::runtime_error'", "error: x"},
	{"npm ERR! code ELIFECYCLE", "error: x"},
	{"\x1b[0m\x1b[1m\x1b[38;5;9merror[E0308]\x1b[0m\x1b[1m: mismatched types\x1b[0m", "error[E0308]: mismatched types"},
	{"\x1b[31mFAIL\x1b[0m src/a.test.ts", "FAIL src/a.test.ts"},
	{"--- \x1b[31mFAIL\x1b[0m: TestBudget (0.00s)", "--- FAIL: TestBudget (0.00s)"},
	{"\x1b[31mpanic\x1b[0m: boom", "panic: boom"},
}

func TestSeverity_decoratedErrorRanksLikeThePlainWord(t *testing.T) {
	for _, tc := range decoratedErrors {
		want := Severity(tc.plain)
		if want == 0 {
			t.Fatalf("%q ranks 0, so it proves nothing", tc.plain)
		}
		if got := Severity(tc.line); got != want {
			t.Errorf("Severity(%q) = %d, want %d as for %q", tc.line, got, want, tc.plain)
		}
	}
}

func TestExtractStep_keepsDecoratedErrorMidLog(t *testing.T) {
	for _, tc := range decoratedErrors {
		log := slices.Repeat([]string{"filler line of output"}, 1001)
		log[500] = tc.line
		out := ExtractStep(StepInput{Log: strings.Join(log, "\n")}, 1024, Default())
		// The exact line: the colors are stripped to rank it, not to print it.
		if !slices.Contains(linesOf(out), tc.line) {
			t.Errorf("the excerpt lost %q", tc.line)
		}
	}
}
