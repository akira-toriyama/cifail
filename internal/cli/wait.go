package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/akira-toriyama/cifail/internal/collect"
	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/model"
	"github.com/akira-toriyama/cifail/internal/wait"
	"github.com/spf13/cobra"
)

var (
	waitRepo     string
	waitSHA      string
	waitRun      int64
	waitPR       int
	waitTimeout  time.Duration
	waitMaxBlock time.Duration
	waitInterval time.Duration
	waitBudget   int
	waitContext  int
	waitJSON     bool
	waitNDJSON   bool
	waitFollow   bool
)

func newWaitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "wait",
		Short: "Block until the current commit's CI runs finish, then print a verdict",
		Long: "wait resolves the workflow runs of a commit (HEAD by default), blocks until\n" +
			"they finish, and prints a worst-of verdict — embedding each failing step's\n" +
			"budgeted excerpts when red. Exit: 0 green or no runs for the commit, 1 red\n" +
			"(a run failed or was cancelled, or with --pr a required check never came),\n" +
			"124 not-concluded (the conclusion says pending=re-run or timed_out), 2 usage,\n" +
			"3 API/IO. The verdict goes to stdout on 0, 1 and 124; on 2 and 3 the error\n" +
			"object goes to stderr.\n\n" +
			"Of the runs that one event started of one workflow on the commit, only the\n" +
			"newest counts, as when GitHub decides a merge. An older one, such as the run\n" +
			"from before a label was added or the title was edited, is not waited for and\n" +
			"cannot turn the verdict red. A note gives the number left out. Newest is by\n" +
			"run id, so re-running an older run does not make it count again: to wait on\n" +
			"such a run, name it with --run <id>. GitHub lists a new run a few seconds\n" +
			"after the label or the edit: a wait that starts sooner judges by the older.\n\n" +
			"The verdict is text: line 1 is the conclusion, then one block per run that\n" +
			"failed or has not finished, then one line per other conclusion naming its\n" +
			"runs. The block of a run that has not finished names each job of it that\n" +
			"has not finished, with the status of the job. More jobs can be left: GitHub\n" +
			"lists a job that waits for another through `needs` only after that one has\n" +
			"finished. --json and --ndjson print the same verdict as JSON, with those\n" +
			"jobs in runs[].unfinished_jobs.\n\n" +
			"Name another target with one of --pr <n> (the pull request's head commit),\n" +
			"--sha <ref> (a full or short sha, a branch or a tag) or --run <id> (that one\n" +
			"run only: a workflow_dispatch run, a rerun, a release run). With --repo none\n" +
			"of the three needs a checkout.\n\n" +
			"With --pr, wait also asks which checks the base branch requires, once the runs\n" +
			"alone would give exit 0. A workflow that never started, for example because\n" +
			"the commit message has [skip ci] in it, leaves no run that could be red. When\n" +
			"nothing has reported a required check 1m later, and no other check is\n" +
			"unfinished, wait prints conclusion=missing_checks and exits 1. The note names\n" +
			"the checks, and so does missing_checks in the JSON.\n" +
			"Nothing changes for a pull request that is closed or merged, for a base branch\n" +
			"that requires no check, and when the token may not read what is required.\n\n" +
			"--follow is for a branch whose next push cancels the runs of the commit before\n" +
			"it (cancel-in-progress). In the place of a cancelled run, wait then takes the\n" +
			"newest run that the same workflow, event and branch have had since, and waits\n" +
			"for it: exit 0 says that this newer run is green, on its own commit. A note\n" +
			"names both runs and that commit, and the JSON has them in runs[].instead_of,\n" +
			"id and sha. The other runs stay those of the target. A run that was cancelled\n" +
			"by hand, or by a re-run of an older commit, has no newer run until the next\n" +
			"push: wait looks for one for 1m, then exits 1. Without --follow, a cancelled\n" +
			"run is red at once.\n\n" +
			"--max-block is how long this one call waits, 9m by default. If CI is still\n" +
			"running then, the call prints conclusion=pending and exits 124: run the same\n" +
			"command again to resume (elapsed is measured from the run's start, so it\n" +
			"stays accurate across re-runs). The default is under the 10m after which an\n" +
			"agent's shell kills a command. Give a longer --max-block only where the\n" +
			"caller lets a command run that long: a call that is killed prints no verdict.\n" +
			"The least --max-block is 1m. That is how long wait gives a commit to list\n" +
			"its first run before it prints conclusion=no_runs, counted from the start of\n" +
			"the call: a shorter call could not print it, however often it is run again.\n\n" +
			"--timeout is the deadline of the runs, not of the call. It counts from the\n" +
			"start of the earliest run that has not finished, so calling wait again does\n" +
			"not extend it. When that run has been going for 10m, --timeout 9m does not\n" +
			"wait: wait polls once, prints conclusion=timed_out and exits 124. To keep\n" +
			"waiting, give a --timeout longer than that run has been going.\n\n" +
			"A call ends at whichever of the two comes first. So a --max-block longer\n" +
			"than the default --timeout of 30m needs a longer --timeout too.\n\n" +
			"A GitHub rate limit does not end the wait: it sleeps until the reset, and a\n" +
			"verdict printed before then says when that is. Nor does a poll that fails on\n" +
			"a 5xx answer, a lost connection or a timeout: wait polls again, and exits 3\n" +
			"when more than " + strconv.Itoa(wait.MaxFailedPolls) + " polls in a row fail that way.\n\n" +
			"A failed run whose log cannot be fetched, such as an expired one, is still\n" +
			"red: exit 1, with its failed jobs and steps and their annotations, and a note\n" +
			"that says why there are no excerpts.\n\n" +
			"When a job failed because GitHub Actions had used up its API rate limit, the\n" +
			"note names the job, the time by which the limit resets, and the `gh run rerun`\n" +
			"command to run after that.",
		Example: "  # push, then block until CI concludes\n" +
			"  git push && cifail wait\n\n" +
			"  # a pull request by number, from any directory\n" +
			"  cifail wait --pr 42 -R owner/repo\n\n" +
			"  # one run by id: a dispatched workflow, a rerun, a release\n" +
			"  cifail wait --run 28083877791 -R owner/repo\n\n" +
			"  # a merge on main, whose runs the next merge cancels\n" +
			"  cifail wait --sha main --follow -R owner/repo\n\n" +
			"  # one call of up to an hour, where the caller lets a command run that long\n" +
			"  cifail wait --pr 42 --max-block 60m --timeout 60m\n\n" +
			"  # a shorter deadline and a tighter budget, as compact JSON\n" +
			"  cifail wait --timeout 20m --budget-bytes 4096 --ndjson",
		Args:          waitArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runWait,
	}
	f := cmd.Flags()
	f.StringVarP(&waitRepo, "repo", "R", "", "target repository as owner/repo (default: the git origin of the working dir)")
	f.StringVar(&waitSHA, "sha", "", "commit to wait on: a full or short sha, a branch or a tag (default: HEAD of the working dir)")
	f.IntVar(&waitPR, "pr", 0, "wait on the head commit of this pull request number")
	f.Int64Var(&waitRun, "run", 0, "wait on this one workflow run id instead of every run of a commit")
	f.BoolVar(&waitFollow, "follow", false, "judge a cancelled run by the newest run that its workflow, event and branch have had since (not with --pr)")
	f.DurationVar(&waitTimeout, "timeout", wait.DefaultTimeout, "overall deadline, counted from the start of the earliest unfinished run, not from this call")
	f.DurationVar(&waitMaxBlock, "max-block", wait.DefaultMaxBlock, "how long this one call waits before it prints conclusion=pending and exits 124, at least 1m")
	f.DurationVar(&waitInterval, "interval", 0, "pause between polls (default: 10s, then 30s once the runs are 2m old and 1m once they are 10m old)")
	f.IntVar(&waitBudget, "budget-bytes", extract.Default().BudgetBytes, "byte budget for the kept log excerpts (per failing run)")
	f.IntVar(&waitContext, "context", extract.Default().Context, "lines of context kept around each matched error line")
	f.BoolVar(&waitJSON, "json", false, "emit the verdict as pretty JSON instead of text")
	f.BoolVar(&waitNDJSON, "ndjson", false, "emit the verdict as compact single-line JSON instead of text")
	return cmd
}

// waitArgs rejects a positional argument with the flags that name a target. A
// bare number is how a caller guesses "wait on PR 42"; cobra's own message for
// it (unknown command "42") names neither flag.
func waitArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return core.Usagef("wait takes no positional argument, got %q: name the target with --pr <n>, --run <id> or --sha <ref>", args[0])
	}
	return nil
}

// startupGrace is how long a commit gets to list its first run before wait says that it
// has none, counted from the start of the call. It is also the least --max-block: a
// call that ends sooner never says so, and the call after it counts from zero again.
var startupGrace = wait.DefaultStartupGrace

func runWait(cmd *cobra.Command, args []string) error {
	if waitBudget <= 0 {
		return core.Usagef("--budget-bytes must be positive, got %d", waitBudget)
	}
	if waitContext < 0 {
		return core.Usagef("--context must be >= 0, got %d", waitContext)
	}
	if waitTimeout <= 0 {
		return core.Usagef("--timeout must be positive, got %s", waitTimeout)
	}
	if waitMaxBlock < startupGrace {
		return core.Usagef("--max-block must be at least %s, got %s: wait gives a commit that long to list its first run "+
			"before it reports no_runs, and a shorter call never could", startupGrace, waitMaxBlock)
	}
	if waitInterval < 0 {
		return core.Usagef("--interval must not be negative, got %s", waitInterval)
	}
	if waitRun < 0 {
		return core.Usagef("--run must be a workflow run id, got %d", waitRun)
	}
	if waitPR < 0 {
		return core.Usagef("--pr must be a pull request number, got %d", waitPR)
	}
	if n := countSet(waitRun != 0, waitPR != 0, waitSHA != ""); n > 1 {
		return core.Usagef("--run, --pr and --sha each name the target: pass at most one")
	}
	if waitFollow && waitPR != 0 {
		// It would mix the runs of two commits, and the pull request is judged by one.
		return core.Usagef("--follow does not go with --pr: after a push, `cifail wait --pr %d` waits for the new head commit", waitPR)
	}
	ctx := cmd.Context()

	dir, err := os.Getwd()
	if err != nil {
		return core.APIf("getwd: %v", err)
	}
	owner, repo, err := gh.ResolveRepo(ctx, waitRepo, dir)
	if err != nil {
		return interruptOr(ctx, err)
	}
	client, err := gh.NewClient(ctx, owner, repo)
	if err != nil {
		return interruptOr(ctx, err)
	}
	cfg := extract.Default()
	cfg.BudgetBytes = waitBudget
	cfg.Context = waitContext

	v, err := wait.Run(ctx, &waitPoller{c: client, cfg: cfg, dir: dir, runID: waitRun, pr: waitPR}, realClock{}, wait.Options{
		Timeout: waitTimeout, Interval: waitInterval,
		MaxBlock: waitMaxBlock, StartupGrace: startupGrace, Follow: waitFollow,
	})
	if err != nil {
		return interruptOr(ctx, err)
	}

	if v.Conclusion == "cancelled" && !waitFollow {
		if v.Note != "" {
			v.Note += "; "
		}
		v.Note += afterCancel()
	}
	switch {
	case waitNDJSON:
		printCompact(v)
	case waitJSON:
		printPretty(v)
	default:
		fmt.Fprint(out, verdictText(v, waitTimeout, waitMaxBlock))
	}
	if code := wait.ExitCode(v); code != core.CodeOK {
		return &core.Error{Code: code, Silent: true}
	}
	return nil
}

// afterCancel is the note on a cancelled run for a call without --follow.
func afterCancel() string {
	if waitPR != 0 {
		return "if a push cancelled the run, the same command run again waits for the new head commit"
	}
	return "if a newer run of the same branch cancelled the run, the same command with --follow waits for the newer one"
}

type waitResolver interface {
	Run(ctx context.Context, runID int64) (gh.RunSummary, error)
	PullHeadSHA(ctx context.Context, pr int) (string, error)
	ResolveCommit(ctx context.Context, ref string) (string, error)
}

// resolveWaitSHA returns the full lowercase sha, because GitHub's head_sha filter
// matches nothing else: for a short or an uppercase sha it returns zero runs, which
// would read as green.
func resolveWaitSHA(ctx context.Context, r waitResolver, dir string) (string, error) {
	switch {
	case waitRun != 0:
		run, err := r.Run(ctx, waitRun)
		if err != nil {
			return "", err
		}
		return run.HeadSHA, nil
	case waitPR != 0:
		return r.PullHeadSHA(ctx, waitPR)
	case waitSHA != "":
		if norm, ok := normalizeSHA(waitSHA); ok {
			return norm, nil
		}
		return r.ResolveCommit(ctx, waitSHA)
	default:
		return gh.CurrentSHA(ctx, dir)
	}
}

func countSet(flags ...bool) int {
	n := 0
	for _, set := range flags {
		if set {
			n++
		}
	}
	return n
}

// waitPoller watches the one run runID, or every run of sha when runID is 0.
type waitPoller struct {
	c     *gh.Client
	cfg   extract.Config
	dir   string
	sha   string
	runID int64
	pr    int // the pull request that sha is the head of, or 0
	// last is what the last Runs returned, by run id.
	last map[int64]gh.RunSummary
}

func (p *waitPoller) Target(ctx context.Context) (string, error) {
	sha, err := resolveWaitSHA(ctx, p.c, p.dir)
	if err != nil {
		return "", err
	}
	p.sha = sha
	return sha, nil
}

func (p *waitPoller) Runs(ctx context.Context) ([]wait.RunState, error) {
	runs, err := p.runs(ctx)
	if err != nil {
		return nil, err
	}
	states := make([]wait.RunState, len(runs))
	p.last = make(map[int64]gh.RunSummary, len(runs))
	for i, r := range runs {
		states[i] = runState(r)
		p.last[r.ID] = r
	}
	return states, nil
}

func (p *waitPoller) Newer(ctx context.Context, runID int64) (wait.RunState, bool, error) {
	newer, ok, err := p.c.NewerRun(ctx, p.last[runID])
	return runState(newer), ok, err
}

func runState(r gh.RunSummary) wait.RunState {
	return wait.RunState{ID: r.ID, WorkflowID: r.WorkflowID, CheckSuiteID: r.CheckSuiteID, Name: r.Name, SHA: r.HeadSHA,
		Status: r.Status, Conclusion: r.Conclusion, Event: r.Event, HTMLURL: r.HTMLURL, StartedAt: r.StartedAt}
}

// Suites is nil for --run: that target is one run by id, so a run missing from
// the commit's run list is not its concern.
func (p *waitPoller) Suites(ctx context.Context) ([]wait.Suite, error) {
	if p.runID != 0 {
		return nil, nil
	}
	suites, err := p.c.ActionsSuites(ctx, p.sha)
	if err != nil {
		return nil, err
	}
	out := make([]wait.Suite, len(suites))
	for i, s := range suites {
		out[i] = wait.Suite{ID: s.ID, Status: s.Status, Conclusion: s.Conclusion, CreatedAt: s.CreatedAt, HTMLURL: s.HTMLURL}
	}
	return out, nil
}

// MissingChecks says nothing for any target but --pr: only a pull request has a base
// branch to ask.
func (p *waitPoller) MissingChecks(ctx context.Context) (wait.MissingChecks, error) {
	if p.pr == 0 {
		return wait.MissingChecks{}, nil
	}
	m, err := p.c.MissingChecks(ctx, p.pr, p.sha)
	return wait.MissingChecks(m), err
}

func (p *waitPoller) runs(ctx context.Context) ([]gh.RunSummary, error) {
	if p.runID == 0 {
		return p.c.RunsForSHA(ctx, p.sha)
	}
	run, err := p.c.Run(ctx, p.runID)
	if err != nil {
		return nil, err
	}
	return []gh.RunSummary{run}, nil
}

func (p *waitPoller) Excerpts(ctx context.Context, runID int64) (*model.Result, error) {
	return collect.CollectPartial(ctx, p.c, gh.Target{RunID: runID}, p.cfg)
}

func (p *waitPoller) Recheck(ctx context.Context, read model.Run) error {
	return collect.Recheck(ctx, p.c, read)
}

// jobsTimeout is how long GitHub may take to list the jobs of every unfinished run.
// wait asks after the ceiling of the call, and the default ceiling leaves a minute
// before an agent's shell kills the command: a verdict without the jobs is worth more
// than none.
var jobsTimeout = 10 * time.Second

// Jobs stops at the first run GitHub does not answer for.
func (p *waitPoller) Jobs(ctx context.Context, runIDs []int64) (map[int64][]wait.JobState, error) {
	limited, cancel := context.WithTimeout(ctx, jobsTimeout)
	defer cancel()
	out := make(map[int64][]wait.JobState, len(runIDs))
	for _, id := range runIDs {
		jobs, err := p.c.AllJobs(limited, id)
		if err != nil {
			if limited.Err() != nil && ctx.Err() == nil {
				err = core.APIf("GitHub took longer than %s to list them", jobsTimeout)
			}
			return out, err
		}
		states := make([]wait.JobState, len(jobs))
		for i, j := range jobs {
			states[i] = wait.JobState{ID: j.ID, Name: j.Name, Status: j.Status, HTMLURL: j.HTMLURL}
		}
		out[id] = states
	}
	return out, nil
}

// normalizeSHA lowercases a full sha (see resolveWaitSHA for why the case matters).
func normalizeSHA(s string) (string, bool) {
	if !isFullSHA(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

func isFullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// realClock's Sleep waits on ctx too, so a Ctrl-C does not sit out the poll interval.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
