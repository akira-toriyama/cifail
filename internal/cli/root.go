// Package cli is cifail's cobra adapter: it parses flags, drives the collect
// pipeline, and renders the result (pretty JSON by default, compact with
// --ndjson; wait prints text unless asked for JSON) — mapping everything to
// cifail's exit-code contract. It holds no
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

// Execute builds the root command, runs it, and maps the result to cifail's
// exit-code contract:
//
//	0 extracted / 1 no failing run / 2 usage|bad input / 3 API|IO / 130 interrupted
//
// On a non-zero exit it prints {"error":{...}} to stderr, keeping stdout pure.
//
// A root context is derived from SIGINT/SIGTERM so a Ctrl-C cancels the in-flight
// work (subprocesses and HTTP requests) rather than orphaning it; once cancelled
// we restore the default signal disposition so a second Ctrl-C hard-kills instead
// of being swallowed if graceful shutdown wedges.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()
	return finish(newRootCmd().ExecuteContext(ctx))
}

// finish maps a returned error to the exit-code contract and renders the stderr
// envelope — unless the error is Silent (wait already wrote its verdict to
// stdout and needs only a nonzero exit code).
func finish(err error) int {
	if err == nil {
		return int(core.CodeOK)
	}
	ce := core.AsError(err)
	if ce == nil {
		// A bare error here is a cobra parse/usage problem, which is a usage
		// error by contract.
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
			"Which command to run:\n" +
			"  cifail         a run is red: print the log of its failed steps, cut to a byte budget\n" +
			"  cifail wait    a commit was pushed: block until its runs finish, then print a verdict\n" +
			"  cifail flake   a run is red: was it flaky (rerun) or real (debug)?\n" +
			"  cifail delta   a failure is real: what changed since the last green run?\n\n" +
			"Output: JSON on stdout, pretty or on one line with --ndjson: the run, each\n" +
			"failed job's failed steps with their annotations and log excerpts, and the\n" +
			"budget that was spent. An excerpt's reason is full, head, tail or match (an\n" +
			"error line and its context); a gap between two excerpts' line ranges means\n" +
			"lines were omitted there. A failed run with no failing job prints the run and\n" +
			"a note with the cause: a job was cancelled because no runner picked it up\n" +
			"(rerun it), or the workflow file has a syntax error.\n\n" +
			"Exit codes: 0 a failing run was found and its log extracted · 1 no failing\n" +
			"run for the target · 2 usage, fix the arguments · 3 GitHub API, network or\n" +
			"IO failure · 130 interrupted. On 1, 2 and 3 one\n" +
			"{\"error\":{\"code\",\"message\"}} object goes to stderr; stdout carries only the\n" +
			"result. wait, flake and delta give 0 and 1 their own meaning, and wait adds\n" +
			"124: each states its codes in its own --help.",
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
	f.IntVar(&flagPR, "pr", 0, "inspect the latest failing run for this pull request number")
	f.StringVar(&flagBranch, "branch", "", "inspect the latest failing run for this branch (default: the current branch)")
	f.Int64Var(&flagRun, "run", 0, "inspect this specific workflow run id")
	f.IntVar(&flagBudget, "budget-bytes", extract.Default().BudgetBytes, "byte budget for the kept log excerpts")
	f.IntVar(&flagContext, "context", extract.Default().Context, "lines of context kept around each matched error line")
	f.BoolVar(&flagNDJSON, "ndjson", false, "emit compact single-line JSON instead of pretty JSON")

	root.AddCommand(newVersionCmd())
	root.AddCommand(newWaitCmd())
	root.AddCommand(newFlakeCmd())
	root.AddCommand(newDeltaCmd())
	return root
}

// runExtract is the root command: resolve the target, collect, render.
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

// resolveTarget picks the run target from the flags, defaulting to the current
// branch when none of --run/--pr/--branch is set.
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

// interruptOr maps err to cifail's silent interrupt exit (130) when ctx was
// cancelled by a signal — so a Ctrl-C during an in-flight request reads as a user
// abort, not a spurious API error — and returns err unchanged otherwise.
func interruptOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return &core.Error{Code: core.CodeInterrupted, Silent: true}
	}
	return err
}

// version flags. Like wait's --ndjson, the version subcommand owns its flag on
// its own flagset: root's --ndjson is a LOCAL (not persistent) flag, so a shared
// one would not reach this subcommand — `cifail version --ndjson` would error.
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
