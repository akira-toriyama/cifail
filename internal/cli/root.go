// Package cli is cifail's cobra adapter: flags, output and exit codes. It holds no
// extraction logic; that lives in internal/{gh,collect,extract}.
package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/akira-toriyama/cifail/internal/collect"
	"github.com/akira-toriyama/cifail/internal/core"
	"github.com/akira-toriyama/cifail/internal/extract"
	"github.com/akira-toriyama/cifail/internal/gh"
	"github.com/akira-toriyama/cifail/internal/version"
	"github.com/spf13/cobra"
)

var (
	flagRepo    string
	flagPR      int
	flagBranch  string
	flagRun     int64
	flagBudget  int
	flagContext int
	flagNDJSON  bool
)

// Execute cancels the work in flight on the first SIGINT or SIGTERM, so no
// subprocess outlives it. The second one gets the default signal behaviour back and
// kills the process, in case the shutdown hangs.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()
	return finish(newRootCmd().ExecuteContext(ctx))
}

func finish(err error) int {
	if err == nil {
		return int(core.CodeOK)
	}
	ce := core.AsError(err)
	if ce == nil {
		// Every error of cifail's own is a *core.Error, so a bare one is cobra
		// rejecting the arguments.
		ce = &core.Error{Code: core.CodeUsage, Msg: err.Error()}
	}
	if !ce.Silent {
		renderError(ce)
	}
	return int(ce.Code)
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "cifail",
		Short: "Extract the failing logs of a GitHub Actions run in a bounded, high-signal form",
		Long: "cifail resolves a PR/branch/run to its latest FAILING workflow run, downloads\n" +
			"the run log archive once, keeps only the failed steps, and pares them to the\n" +
			"error lines (plus context) that fit a byte budget — emitting JSON for an agent\n" +
			"instead of the ~130 KB `gh run view --log-failed` dump.\n\n" +
			"With no target flags it inspects the current branch of the repo in the working\n" +
			"directory, reusing your `gh` CLI authentication.\n\n" +
			"Which run it takes:\n" +
			"  --pr      the newest failed run on the head commit, out of the runs that\n" +
			"            `cifail wait` counts: of the runs that one event started of one\n" +
			"            workflow, only the newest. When none of them failed, the exit code is\n" +
			"            1, and the error names a failed run that a newer one replaced, with\n" +
			"            the newer one. It also names the command to run next: `cifail --run`\n" +
			"            for a run that concluded cancelled, timed_out or startup_failure, and\n" +
			"            `cifail wait --pr` while a run has not finished.\n" +
			"  --branch  the newest failed run in the branch's history, also when a newer run\n" +
			"            passed, on the same commit or a later one\n" +
			"  --run     that run, when it concluded failure, cancelled, timed_out or\n" +
			"            startup_failure, or when it has not finished and a job of it\n" +
			"            has failed or was cancelled\n" +
			"--pr and --branch do not take a run that has not finished. --run takes one\n" +
			"once a job of it has failed or was cancelled: it prints the jobs that have\n" +
			"failed so far, and the note says why each cancelled job was stopped. Before\n" +
			"that the exit code is 1, and the error names the `cifail wait` command for\n" +
			"the run.\n\n" +
			"Which command to run:\n" +
			"  cifail         a run is red: print the log of its failed steps, cut to a byte budget\n" +
			"  cifail wait    a commit was pushed: block until its runs finish, then print a verdict\n" +
			"  cifail flake   a run is red: was it flaky (rerun) or real (debug)?\n" +
			"  cifail delta   a failure is real: what changed since the last green run?\n\n" +
			"Output: JSON on stdout, pretty or on one line with --ndjson: the run, each\n" +
			"failed job's failed steps with their annotations and log excerpts, and the\n" +
			"budget that was spent. An excerpt's reason is full, head, tail or match (an\n" +
			"error line and its context); a gap between two excerpts' line ranges means\n" +
			"lines were omitted there. A line longer than its step's share of the budget\n" +
			"keeps its start and its end around the mark [... N bytes omitted ...]. A run\n" +
			"with no failed job prints the run, no jobs, and a note with the cause: its jobs\n" +
			"were cancelled, with GitHub's reason (a newer run, a time limit, no runner), or\n" +
			"the workflow file has a syntax error. The note of a cancelled run gives that\n" +
			"reason also when a job failed. A run that has not finished has a status other\n" +
			"than completed and an empty conclusion. Its note says that it goes on, names\n" +
			"the `cifail wait` command for it, and counts the jobs that have not finished\n" +
			"among those GitHub lists so far. It also gives GitHub's reason for each\n" +
			"cancelled job, whether or not a job has failed. When a job failed because\n" +
			"GitHub Actions had used up its API rate limit, the note names the job, the time\n" +
			"by which the limit resets, and the `gh run rerun` command to run after that.\n\n" +
			"Exit codes: 0 a red run was found, or a failed or cancelled job of a run that\n" +
			"has not finished, and its log or the cause printed · 1 no red run for the\n" +
			"target, or the run has not finished and no job of it has failed or was\n" +
			"cancelled · 2 usage, fix the arguments · 3 GitHub API, network or IO failure ·\n" +
			"130 interrupted. On 1, 2 and 3 one {\"error\":{\"code\",\"message\"}} object\n" +
			"goes to stderr; stdout carries only the result. wait, flake and delta give 0\n" +
			"and 1 their own meaning, and wait adds 124: each states its codes in its own\n" +
			"--help.",
		Example: "  # the latest failing run for the current branch\n" +
			"  cifail\n\n" +
			"  # a specific PR, with a tighter budget\n" +
			"  cifail --pr 42 --budget-bytes 4096\n\n" +
			"  # a specific run in another repo, compact one-line JSON\n" +
			"  cifail --repo akira-toriyama/chord --run 28083877791 --ndjson",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Resolve().String(),
		RunE:          runExtract,
	}
	root.SetVersionTemplate("cifail {{.Version}}\n")

	f := root.Flags()
	f.StringVarP(&flagRepo, "repo", "R", "", "target repository as owner/repo (default: the git origin of the working dir)")
	f.IntVar(&flagPR, "pr", 0, "inspect the newest failing run that counts on the head commit of this pull request number")
	f.StringVar(&flagBranch, "branch", "", "inspect the newest failing run in the history of this branch (default: the current branch)")
	f.Int64Var(&flagRun, "run", 0, "inspect this workflow run id: a run that failed, was cancelled, timed out or could not start, or an unfinished run with a failed or cancelled job")
	f.IntVar(&flagBudget, "budget-bytes", extract.Default().BudgetBytes, "byte budget for the kept log excerpts")
	f.IntVar(&flagContext, "context", extract.Default().Context, "lines of context kept around each matched error line")
	f.BoolVar(&flagNDJSON, "ndjson", false, "emit compact single-line JSON instead of pretty JSON")

	root.AddCommand(newVersionCmd())
	root.AddCommand(newWaitCmd())
	root.AddCommand(newFlakeCmd())
	root.AddCommand(newDeltaCmd())
	return root
}

func runExtract(cmd *cobra.Command, args []string) error {
	if flagBudget <= 0 {
		return core.Usagef("--budget-bytes must be positive, got %d", flagBudget)
	}
	if flagContext < 0 {
		return core.Usagef("--context must be >= 0, got %d", flagContext)
	}
	ctx := cmd.Context()

	dir, err := os.Getwd()
	if err != nil {
		return core.APIf("getwd: %v", err)
	}

	owner, repo, err := gh.ResolveRepo(ctx, flagRepo, dir)
	if err != nil {
		return interruptOr(ctx, err)
	}

	target, err := resolveTarget(ctx, dir)
	if err != nil {
		return interruptOr(ctx, err)
	}

	client, err := gh.NewClient(ctx, owner, repo)
	if err != nil {
		return interruptOr(ctx, err)
	}

	cfg := extract.Default()
	cfg.BudgetBytes = flagBudget
	cfg.Context = flagContext

	result, err := collect.Collect(ctx, client, target, cfg)
	if err != nil {
		return interruptOr(ctx, err)
	}
	return renderResult(result)
}

func resolveTarget(ctx context.Context, dir string) (gh.Target, error) {
	switch {
	case flagRun != 0:
		return gh.Target{RunID: flagRun}, nil
	case flagPR != 0:
		return gh.Target{PR: flagPR}, nil
	case flagBranch != "":
		return gh.Target{Branch: flagBranch}, nil
	default:
		branch, err := gh.CurrentBranch(ctx, dir)
		if err != nil {
			return gh.Target{}, err
		}
		return gh.Target{Branch: branch}, nil
	}
}

// interruptOr keeps a Ctrl-C during a request from reading as an API error.
func interruptOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return &core.Error{Code: core.CodeInterrupted, Silent: true}
	}
	return err
}

// version owns its --ndjson: root's is a local flag and does not reach a subcommand.
var versionNDJSON bool

func newVersionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the cifail version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			info := version.Resolve()
			if versionNDJSON {
				printCompact(info)
				return nil
			}
			fmt.Fprintf(out, "cifail %s\n", info.String())
			return nil
		},
	}
	cmd.Flags().BoolVar(&versionNDJSON, "ndjson", false, "emit compact single-line JSON instead of pretty JSON")
	return cmd
}
