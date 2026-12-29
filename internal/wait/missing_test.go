package wait

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
)

// The commit message of a pull request quoted `[skip ci]`. Only CodeQL ran, and wait
// printed success while 13 required checks had not reported (glyph pull request 457,
// 2026-12-29).
func TestAGreenVerdictNeedsTheRequiredChecks(t *testing.T) {
	codeql := completed(1, "CodeQL", "success")
	lacks := MissingChecks{Base: "main", Names: []string{"build", "lint / lint"}}
	unfinished := lacks
	unfinished.Unfinished = []string{"license/cla"}
	none := MissingChecks{Base: "main"}
	for _, tc := range []struct {
		name       string
		polls      [][]RunState
		missing    []MissingChecks
		conclusion string
		exit       core.Code
		names      []string
		after      time.Duration // how long the call lasts
	}{
		{"all of them have reported", [][]RunState{{codeql}}, []MissingChecks{none},
			"success", 0, nil, 0},
		{"two never report", [][]RunState{{codeql}}, []MissingChecks{lacks},
			"missing_checks", 1, lacks.Names, time.Minute},
		{"they are listed late", [][]RunState{{codeql}}, []MissingChecks{lacks, lacks, none},
			"success", 0, nil, 20 * time.Second},
		{"their run is listed late", [][]RunState{{codeql}, {codeql, running(2, "ci")}, {codeql, completed(2, "ci", "success")}},
			[]MissingChecks{lacks, none}, "success", 0, nil, 20 * time.Second},
		{"their run is listed late and red", [][]RunState{{codeql}, {codeql, completed(2, "ci", "failure")}},
			[]MissingChecks{lacks}, "failure", 1, nil, 10 * time.Second},
		// The minute counts from the end of what was unfinished, and not from the call.
		{"never, after a run that ended", [][]RunState{{running(1, "CodeQL")}, {running(1, "CodeQL")}, {codeql}},
			[]MissingChecks{lacks}, "missing_checks", 1, lacks.Names, 80 * time.Second},
		{"never, after another check that ended", [][]RunState{{codeql}},
			[]MissingChecks{lacks, unfinished, lacks}, "missing_checks", 1, lacks.Names, 80 * time.Second},
		{"another check goes on, and none is missing", [][]RunState{{codeql}}, []MissingChecks{{Base: "main", Unfinished: unfinished.Unfinished}},
			"success", 0, nil, 0},
		{"another check does not finish", [][]RunState{{codeql}}, []MissingChecks{unfinished},
			"pending", core.CodeNotConcluded, lacks.Names, 9 * time.Minute},
		{"no run at all", [][]RunState{{}}, []MissingChecks{lacks},
			"missing_checks", 1, lacks.Names, time.Minute},
		{"no run at all, and none is required", [][]RunState{{}}, nil,
			"no_runs", 0, nil, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			v, err := Run(context.Background(), &fakePoller{polls: tc.polls, missing: tc.missing}, clk, opts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.conclusion || ExitCode(v) != tc.exit {
				t.Errorf("got %s (exit %d), want %s (exit %d)", v.Conclusion, ExitCode(v), tc.conclusion, tc.exit)
			}
			if !slices.Equal(v.MissingChecks, tc.names) {
				t.Errorf("missing checks = %q, want %q", v.MissingChecks, tc.names)
			}
			if got := clk.Now().Sub(epoch); got != tc.after {
				t.Errorf("the call lasted %s, want %s", got, tc.after)
			}
			if says := strings.Contains(v.Note, "main requires 2 check(s) that nothing has reported on this commit: build, lint / lint"); says != (tc.names != nil) {
				t.Errorf("note = %q", v.Note)
			}
			if says := strings.Contains(v.Note, missingNote); says != (tc.conclusion == "missing_checks") {
				t.Errorf("note = %q, want the reasons only when the checks do not come", v.Note)
			}
			if says := strings.HasSuffix(v.Note, "another check is unfinished: license/cla"); says != (tc.conclusion == "pending") {
				t.Errorf("note = %q, want what the call still waits for", v.Note)
			}
		})
	}
}

// The question costs requests, and its answer changes nothing here.
func TestTheRequiredChecksAreNotAskedFor(t *testing.T) {
	for name, runs := range map[string][]RunState{
		"a run is red":            {completed(1, "ci", "success"), completed(2, "lint", "failure")},
		"a run was cancelled":     {completed(1, "ci", "success"), completed(2, "lint", "cancelled")},
		"a run is not at its end": {completed(1, "ci", "success"), running(2, "lint")},
	} {
		t.Run(name, func(t *testing.T) {
			p := &fakePoller{polls: [][]RunState{runs}, missing: []MissingChecks{{Base: "main", Names: []string{"build"}}}}
			if _, err := Run(context.Background(), p, newClock(), opts()); err != nil {
				t.Fatal(err)
			}
			if p.missingCalls != 0 {
				t.Errorf("asked %d times", p.missingCalls)
			}
		})
	}
}

func TestAFailedQuestionForTheRequiredChecksIsAskedAgain(t *testing.T) {
	p := &fakePoller{polls: [][]RunState{{completed(1, "CodeQL", "success")}},
		missingErrs: []error{&core.TransientError{Err: core.APIf("502")}}}
	v, err := Run(context.Background(), p, newClock(), opts())
	if err != nil || v.Conclusion != "success" || p.missingCalls != 2 {
		t.Errorf("got %s (%v) after %d questions, want success after 2", v.Conclusion, err, p.missingCalls)
	}
}

// slowAnswers takes 2 seconds to say what is missing, so that the first answer comes after
// the start of the call.
type slowAnswers struct {
	*fakePoller
	clk *fakeClock
}

func (p *slowAnswers) MissingChecks(ctx context.Context) (MissingChecks, error) {
	p.clk.t = p.clk.t.Add(2 * time.Second)
	return p.fakePoller.MissingChecks(ctx)
}

// Every call would otherwise end as pending, however often the command is run again.
func TestACallWithTheLeastMaxBlockSaysThatChecksAreMissing(t *testing.T) {
	clk := newClock()
	p := &slowAnswers{clk: clk, fakePoller: &fakePoller{polls: [][]RunState{{completed(1, "CodeQL", "success")}},
		missing: []MissingChecks{{Base: "main", Names: []string{"build"}}}}}
	o := opts()
	o.MaxBlock = o.StartupGrace
	v, err := Run(context.Background(), p, clk, o)
	if err != nil || v.Conclusion != "missing_checks" {
		t.Errorf("got %s (%v), want missing_checks", v.Conclusion, err)
	}
}
