package wait

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/model"
)

func followOpts() Options {
	o := opts()
	o.Follow = true
	return o
}

func at(r RunState, sha string) RunState {
	r.SHA = sha
	return r
}

const noNewer = "no newer run was found to follow in the place of a cancelled one"

// Four times in one day, the run that a lead waited for on the main branch of dotfiles
// was cancelled by the next merge, and the lead had to look for the newer run by hand
// (2026-12-27, projects task t-xcf8).
func TestFollowWaitsForTheRunThatReplacedACancelledOne(t *testing.T) {
	const next, last = "2222222bbbb", "3333333cccc"
	lint := completed(2, "lint", "success")
	for _, tc := range []struct {
		name   string
		newer  []RunState
		want   string
		exit   core.Code
		id     int64
		sha    string
		commit string
		waited time.Duration
	}{
		{"it is green already", []RunState{at(completed(5, "ci", "success"), next)},
			"success", 0, 5, next, "2222222", 0},
		{"it ends green", []RunState{at(running(5, "ci"), next), at(running(5, "ci"), next), at(completed(5, "ci", "success"), next)},
			"success", 0, 5, next, "2222222", 20 * time.Second},
		{"it ends red", []RunState{at(running(5, "ci"), next), at(completed(5, "ci", "failure"), next)},
			"failure", 1, 5, next, "2222222", 10 * time.Second},
		{"it is cancelled in its turn", []RunState{at(running(5, "ci"), next), at(running(8, "ci"), last), at(completed(8, "ci", "success"), last)},
			"success", 0, 8, last, "3333333", 20 * time.Second},
		{"GitHub lists it late", []RunState{{}, at(running(5, "ci"), next), at(completed(5, "ci", "success"), next)},
			"success", 0, 5, next, "2222222", 20 * time.Second},
		{"it is cancelled, and GitHub lists the next one late",
			[]RunState{at(completed(5, "ci", "cancelled"), next), at(completed(8, "ci", "success"), last)},
			"success", 0, 8, last, "3333333", 10 * time.Second},
		{"GitHub lists it late, and over a minute later the next one too",
			slices.Concat([]RunState{{}}, slices.Repeat([]RunState{at(running(5, "ci"), next)}, 7),
				[]RunState{at(completed(5, "ci", "cancelled"), next), at(completed(8, "ci", "success"), last)}),
			"success", 0, 8, last, "3333333", 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			p := &fakePoller{
				polls: [][]RunState{{completed(1, "ci", "cancelled"), lint}},
				newer: map[int64][]RunState{1: tc.newer},
				excerpts: map[int64]*model.Result{5: {Jobs: []model.Job{{ID: 9, Name: "build"}},
					Budget: model.Budget{LimitBytes: 10, UsedBytes: 4}}},
			}
			v, err := Run(context.Background(), p, clk, followOpts())
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != tc.want || ExitCode(v) != tc.exit || v.SHA != "sha" {
				t.Errorf("got %s (exit %d) for %s, want %s (exit %d) for sha", v.Conclusion, ExitCode(v), v.SHA, tc.want, tc.exit)
			}
			if r := v.Runs[0]; r.ID != tc.id || r.InsteadOf != 1 || r.SHA != tc.sha {
				t.Errorf("run = %+v, want run %d of %s instead of run 1", r, tc.id, tc.sha)
			}
			if r := v.Runs[1]; r.ID != 2 || r.InsteadOf != 0 || r.SHA != "" {
				t.Errorf("run = %+v, want run 2 as it is", r)
			}
			wantNote := "ci: run 1 was cancelled, and the newest run of its workflow, event and branch counts instead: " +
				"run " + map[int64]string{5: "5", 8: "8"}[tc.id] + " of commit " + tc.commit
			if v.Note != wantNote {
				t.Errorf("note = %q, want %q", v.Note, wantNote)
			}
			if hasLog := len(v.Runs[0].Jobs) > 0; hasLog != (tc.want == "failure") {
				t.Errorf("jobs = %+v for a run that ended %s", v.Runs[0].Jobs, tc.want)
			}
			if waited := clk.Now().Sub(epoch); waited != tc.waited {
				t.Errorf("waited %s, want %s", waited, tc.waited)
			}
		})
	}
}

// A person cancelled the run, or the re-run of an older commit did: on 2026-12-27 the
// re-run of dotfiles run 52081099613 cancelled run 52084275231 of the commit after it. No
// newer run is there, and an older commit does not have the change that is waited for.
func TestFollowEndsCancelledWithoutANewerRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		maxBlock time.Duration
		waited   time.Duration
	}{
		{"after GitHub had the time to list one", 540 * time.Second, 60 * time.Second},
		{"and a call that ends before then does not say pending", 30 * time.Second, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newClock()
			p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "cancelled")}}}
			o := followOpts()
			o.MaxBlock = tc.maxBlock
			v, err := Run(context.Background(), p, clk, o)
			if err != nil {
				t.Fatal(err)
			}
			if v.Conclusion != "cancelled" || ExitCode(v) != 1 || v.Runs[0].ID != 1 || v.Note != noNewer {
				t.Errorf("got %+v, want run 1 cancelled and the note", v)
			}
			if waited := clk.Now().Sub(epoch); waited != tc.waited {
				t.Errorf("waited %s, want %s", waited, tc.waited)
			}
		})
	}
}

// The minute counts from the poll that finds the run cancelled, not from the call.
func TestFollowLooksForAMinuteAfterALongRunIsCancelled(t *testing.T) {
	clk := newClock()
	polls := [][]RunState{}
	for range 12 {
		polls = append(polls, []RunState{running(1, "ci")})
	}
	p := &fakePoller{polls: append(polls, []RunState{completed(1, "ci", "cancelled")})}
	v, err := Run(context.Background(), p, clk, followOpts())
	if err != nil {
		t.Fatal(err)
	}
	if waited := clk.Now().Sub(epoch); v.Conclusion != "cancelled" || waited != 180*time.Second {
		t.Errorf("got %s after %s, want cancelled after 3m0s", v.Conclusion, waited)
	}
}

func TestWithoutFollowACancelledRunIsRedAtOnce(t *testing.T) {
	clk := newClock()
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "cancelled")}},
		newer: map[int64][]RunState{1: {completed(5, "ci", "success")}}}
	v, err := Run(context.Background(), p, clk, opts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "cancelled" || ExitCode(v) != 1 || v.Note != "" || len(p.newerAsked) != 0 || len(clk.slept) != 0 {
		t.Errorf("got %+v after asking for %v and sleeping %v, want cancelled at once", v, p.newerAsked, clk.slept)
	}
}

// Only a cancelled run gives way. A run that failed is a result, and one that is
// started again is waited for as it is.
func TestFollowLeavesOtherRunsAlone(t *testing.T) {
	p := &fakePoller{
		polls: [][]RunState{
			{completed(1, "ci", "failure"), completed(2, "lint", "timed_out"), queued(3, "docs")},
			{completed(1, "ci", "failure"), completed(2, "lint", "timed_out"), completed(3, "docs", "success")},
		},
		excerpts: map[int64]*model.Result{1: {}},
	}
	v, err := Run(context.Background(), p, newClock(), followOpts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || len(p.newerAsked) != 0 {
		t.Errorf("got %s after asking for %v, want failure and no question", v.Conclusion, p.newerAsked)
	}
}

// No newer run can make a commit green that another run has made red.
func TestFollowDoesNotLookLongerWhenAnotherRunFailed(t *testing.T) {
	clk := newClock()
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "cancelled"), completed(2, "lint", "failure")}},
		excerpts: map[int64]*model.Result{2: {}}}
	v, err := Run(context.Background(), p, clk, followOpts())
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "failure" || len(clk.slept) != 0 || !slices.Equal(p.newerAsked, []int64{1}) {
		t.Errorf("got %s after asking for %v and sleeping %v, want failure at once", v.Conclusion, p.newerAsked, clk.slept)
	}
}

func TestFollowPendingNamesTheNewerRun(t *testing.T) {
	o := followOpts()
	o.MaxBlock = 30 * time.Second
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "cancelled")}},
		newer: map[int64][]RunState{1: {at(running(5, "ci"), "2222222bbbb")}},
		jobs:  map[int64][]JobState{5: {job(50, "build", "in_progress")}}}
	v, err := Run(context.Background(), p, newClock(), o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Conclusion != "pending" || v.Runs[0].ID != 5 || len(v.Runs[0].UnfinishedJobs) != 1 ||
		!strings.HasPrefix(v.Note, "ci: run 1 was cancelled, ") || strings.Contains(v.Note, noNewer) {
		t.Errorf("got %+v, want pending with the job of run 5", v)
	}
}

func TestFollowOutlastsAFailedQuestion(t *testing.T) {
	p := &fakePoller{polls: [][]RunState{{completed(1, "ci", "cancelled")}}, newerErr: errBadGateway,
		newer: map[int64][]RunState{1: {completed(5, "ci", "success")}}}
	clk := newClock()
	clk.onSleep = func() {
		if len(p.newerAsked) == MaxFailedPolls {
			p.newerErr = nil
		}
	}
	v, err := Run(context.Background(), p, clk, followOpts())
	if err != nil || v.Conclusion != "success" {
		t.Errorf("got %+v (%v), want the verdict of run 5", v, err)
	}

	p = &fakePoller{polls: p.polls, newerErr: errBadGateway}
	if _, err := Run(context.Background(), p, newClock(), followOpts()); core.ExitCode(err) != int(core.CodeAPI) {
		t.Errorf("err = %v, want the API error: whether a newer run is there is not known", err)
	}
}
