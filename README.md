# cifail

> Bounded, high-signal extraction of a GitHub Actions run's failing logs — built for agents, not dashboards.

`gh run view --log-failed` dumps the *entire* failing job log (measured at ~130 KB
for a single Swift-test job). The Checks API annotations are no substitute: they
carry the real error only when a problem matcher fires — and the common matchers
miss `go test` failures (`file.go:15: msg`), have nothing for Swift, and often
record just `Process completed with exit code 1.`

cifail closes that gap. It resolves a PR / branch / run to its latest **failing**
workflow run, downloads the run log archive **once**, keeps only the **failed
steps**, and pares them to the error lines (plus context) that fit a byte
budget — emitting JSON an agent can read in one turn.

```console
$ cifail --repo akira-toriyama/chord --run 28083877791 | wc -c
9173                       # was ~134 KB via `gh run view --log-failed`
```

The kept excerpts still contain exactly what matters:

```
✘ Test showWithoutFileReportsExit3() ... Expectation failed: (out?.exitCode → 0) == 3
✘ Suite CLIDispatchTests failed after 2.394 seconds with 2 issues.
##[error]Process completed with exit code 1.
```

**When to reach for which.** cifail is four commands, one for each question a
CI run raises:

| When | Command |
| --- | --- |
| a commit was pushed, and its runs have to finish | `cifail wait` |
| a run is red, and its log is needed | `cifail` |
| a run is red: rerun it or debug it? | `cifail flake` |
| the failure is real: what changed since the last green run? | `cifail delta` |

cifail reads GitHub Actions only. For the output of a local build or test run,
[pare](https://github.com/akira-toriyama/pare) trims it to its head, its tail
and its error lines. For
a pull request's merge state, [prq](https://github.com/akira-toriyama/prq)
answers in one call.

## Install

```sh
brew install akira-toriyama/tap/cifail
# or
go install github.com/akira-toriyama/cifail/cmd/cifail@latest
# or from a checkout
./install.sh            # → ~/.local/bin/cifail
# or with nix
nix run github:akira-toriyama/cifail -- --help
```

Each [release](https://github.com/akira-toriyama/cifail/releases) has archives for
Linux and macOS (amd64 and arm64) and `checksums.txt`. To check that an archive
was built by a workflow of this repository, run
`gh attestation verify <archive> --repo akira-toriyama/cifail`.

## Quickstart

```sh
git push && cifail wait                       # block until the pushed commit's runs finish
cifail wait --pr 42 -R owner/repo             # the same for a pull request, from any directory

cifail                                        # latest failing run for the current branch
cifail --pr 42                                # a specific pull request
cifail --repo owner/repo --run 123456789      # a specific run in another repo
cifail --budget-bytes 4096 --context 2        # tighter budget, less context

cifail flake 123456789                        # rerun or debug?
cifail delta 123456789                        # what changed since the last green run
```

## Claude Code / agent integration

**The contract is `cifail --help`**, printed by the binary rather than kept
here: which command answers which question, the shape of the output, the exit
codes, and the error object on stderr. `cifail wait --help`,
`cifail flake --help` and `cifail delta --help` state each command's own flags
and exit codes.

**Compatibility.** These change only with a new major version: the commands, the
flags, the exit codes, the JSON fields with their meaning, and the layout of
`cifail wait`'s text. A minor version can add a field, a value of `conclusion`,
a flag, or a kind of line to the block of a run in that text. Which log lines an
excerpt keeps, and the wording of a note or an error message, can change in any
version.

Authentication reuses the `gh` CLI token (`gh auth token`); cifail needs no
setup of its own. Ctrl-C cancels the in-flight work (the `git`/`gh` child and
any HTTP request) and exits `130`; a second Ctrl-C hard-kills.

Without `--repo`, cifail reads owner/repo from the working directory's `origin`
remote, as `git remote get-url origin` prints it (after any
`url.<base>.insteadOf` rule), when its host names github.com: `github.com`,
`ssh.github.com`, or an ssh config alias spelled `github.com.<name>` or
`github.com-<name>`. cifail talks only to github.com, so a remote on any other
host, GitHub Enterprise included, stops with exit `2`, and so does an alias of
another spelling, which only the ssh config resolves: pass `--repo owner/repo`.

The sections below hold what a help page has no room for: one example of each
command's output, and the reasons behind its behavior.

## `cifail` — the log of a red run

The output is one JSON document:

```jsonc
{
  "run":    { "id": 123, "conclusion": "failure", "head_sha": "…", "html_url": "…" },
  "jobs":   [ { "name": "build",
                "failed_steps": [ { "number": 5, "name": "…",
                                    "annotations": [ … ],
                                    "excerpts":    [ { "start_line": 1180, "reason": "match", "lines": [ … ] } ],
                                    "omitted_lines": 1210 } ] } ],
  "budget": { "limit_bytes": 8192, "used_bytes": 5094, "omitted_lines": 1210 }
}
```

How cifail gets there:

1. **Resolve** the target to a run: `--run <id>`, `--pr <n>`, `--branch <b>`, or
   (default) the current branch of the working directory.
   - `--pr` picks the newest run whose conclusion is `failure` on the head commit,
     out of the runs that [`cifail wait`](#cifail-wait--block-until-ci-concludes)
     counts. A failed run does not count when a newer run of the same workflow and
     event has replaced it. If no run that counts has failed, cifail exits `1`.
     If a failed run was replaced, the message names the newest such run and the
     run that replaced it. The message also names the command to run next:
     `cifail --run <id>` for each run that counts and was cancelled, timed out or
     could not start, and `cifail wait --pr <n>` while a run has not finished.
   - `--branch` picks the newest run whose conclusion is `failure` in the history
     of the branch, also when a newer run passed.
   - `--run` also takes a run that was cancelled, timed out or could not start,
     and a run that has not finished once a job of it has failed or was
     cancelled. While another job still waits for a runner, the log of a failed
     job is complete, and GitHub gives the reason of a cancelled one.
     [prq](https://github.com/akira-toriyama/prq) names `cifail --run` for a
     failed or cancelled check of such a run.

   When no job of the run failed, `jobs` is empty and `note` gives the cause. The
   `note` of a cancelled run names its cancelled jobs with GitHub's reason, also
   when a job failed. The log of a gate job, which fails because another job was
   cancelled, does not hold that reason. The `note` of a run that has not
   finished names its cancelled jobs whether or not a job has failed: such a run
   has no conclusion yet to go by.
2. **Find the failed steps** via `/actions/runs/{id}/jobs` (failed jobs → failed
   steps only).
3. **Merge annotations** (`/check-runs/{jobId}/annotations`) — free and tiny, but
   supplementary since they're sparse.
4. **Download the log archive once** and take each failed step's own log from it:
   the step's file, which GitHub keeps there for about an hour, else the lines of
   the job log between the step's start and end. GitHub gives those times in whole
   seconds, so lines of another step that ran in the same second can remain. A job
   that is not in the archive, or that shares its name with another job, has its
   log downloaded by job id. A failed step whose own log cannot be found is named
   in `note`.
5. **Extract within budget**: a severity ladder (`##[error]`, `--- FAIL`,
   `panic:`, `✘`, `error:`, …) finds the error lines; each is kept with context,
   the head and tail are anchored, and the budget is spent error-first and
   biased toward the end of the log — where the failure usually surfaces.

A job can fail because GitHub Actions has used up its API rate limit, which all
workflows of a repository share. The `note` names such a job, the time by which
the limit resets, and the command to run after that. `cifail wait` has the same
text in its `note:` line:

```console
$ cifail --run 52061859119 -R akira-toriyama/dotfiles | jq -r .note
job "lint / lint" failed on GitHub's API rate limit for GitHub Actions, not on the content of the commit; the limit resets by 2026-12-27T06:26:43Z, and then `gh run rerun 52061859119 --failed` runs the failed jobs again
```

The time is one hour after GitHub refused the request, the length of
[GitHub's quota window](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api).
The limit can reset earlier, and other workflows can use it up again.

The message `API rate limit exceeded for installation` in a log is not enough for
this `note`. The first failed step of the job must have ended on it, with no
other error before it, because a later step can meet the limit in a job that the
commit has already failed. This was measured on 109 failed jobs of
akira-toriyama/dotfiles from 2026-12-27, a day on which that limit was used up.
The first failed step of 82 had the message in its log. The `note` names 74 of
them. The other 8 are jobs of `review-gate`, which wrote an error of its own
after the message.

For a run that has not finished, GitHub answers 404 for the log archive, so
cifail downloads the log of each failed job by job id. The `note` of such a run
counts the unfinished jobs among those GitHub lists, and more can be left:
GitHub lists a job that waits for another through `needs` only after that one
has finished. Both were measured on 2026-12-24 on two runs of glyph-livefire,
[51541689350](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51541689350)
and
[51541689490](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51541689490).

A job that runs past its `timeout-minutes` concludes `cancelled`, and its run
goes on while another job waits for a runner. This was measured on 2026-12-25 on
three runs of glyph-livefire. In
[51613153338](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51613153338),
where no job had failed, and in
[51613153333](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51613153333),
where a gate job failed 9 seconds after the cancellation, the `note` held
GitHub's reason within 4 seconds of the cancellation.
[51613153353](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51613153353)
had the job over its time limit and the gate job, and no job that waited for a
runner. It concluded `cancelled`, so the `note` of the finished run names the
cancelled job too.

## `cifail wait` — block until CI concludes

`git push && cifail wait` resolves the workflow runs of the pushed commit (HEAD
by default), blocks until they finish, and prints a worst-of verdict. On red it
embeds each failing step's budgeted excerpts.

`--run` is the handle for a run its head sha does not single out: a dispatched
run or a rerun shares the sha with runs that finished earlier.

`--pr` can follow a push at once. For about a second after the push, GitHub's
pull request API still names the commit before it as the head (measured
2026-12-24), so cifail asks an open pull request's branch for its newest commit.

The verdict is text. Line 1 is the conclusion, the run count, the seconds since
the first run started, and the short sha. A run that failed or has not finished
gets a block with its URL; every other run is named on one line per conclusion
(`ci ×2` when two runs share a name).

```console
$ git push && cifail wait
failure · 3 runs · 312s · 1c27b08
failure: ci (push) https://github.com/owner/repo/actions/runs/42
  job "build" step 5 "go test" (40 lines omitted)
    failure internal/x.go:12: undefined: y
    log line 40 (match):
      --- FAIL: TestX
          x_test.go:9: got 1
success: lint, release
budget: 5100 of 8192 bytes used, 40 log lines omitted (raise --budget-bytes for more)
```

A green verdict is two lines:

```console
$ cifail wait --pr 42
success · 3 runs · 156s · 1c27b08
success: ci, lint, release
```

When the call ends before the runs do, the block of a run that has not finished
names each of its jobs that has not finished, with the status of the job:

```console
$ cifail wait --sha 70aa40d -R akira-toriyama/glyph-livefire --max-block 1m
pending · 2 runs · 115s · 70aa40d
queued: probe-unfinished (push) https://github.com/akira-toriyama/glyph-livefire/actions/runs/51602277809
  job "slow" in_progress
  job "never" queued
success: probe-green
note: more jobs can be left than the unfinished ones named here: GitHub lists a job that waits for another through `needs` only after that one has finished
next: not finished within this call; run the same command again to keep waiting
```

This is
[run 51602277809](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51602277809)
of glyph-livefire, read on 2026-12-24. Its workflow has four jobs: `slow` was
running, no runner takes `never`, `done` had finished, and `after` waits for
`never` through `needs`. GitHub did not list `after`, so `wait` could not name
it, and the note says that more jobs can be left.

`wait` asks for the jobs once, when the call ends with `pending` or `timed_out`,
and not at each poll. That is one request for each unfinished run, and one more
for every further 100 jobs of a run. GitHub gets 10 seconds to answer all of
them, because the default `--max-block` leaves one minute before an agent's
shell kills the command. A verdict whose jobs GitHub did not list is the same
otherwise, with the same exit code, and its note says why they are missing.
After a poll that failed, `wait` does not ask, and the note says that the runs
are as last seen. `TestAVerdictThatIsNotFinalNamesTheUnfinishedJobs`,
`TestAVerdictStandsWithoutTheJobs` and `TestTheJobsAreNotAskedFor` hold `wait`
to this, and `TestWaitThatEndsPendingNamesTheUnfinishedJobs` runs the whole
command against a scripted GitHub.

`--json` prints the same verdict as pretty JSON and `--ndjson` as one line. The
unfinished jobs are under `runs[].unfinished_jobs`, each with its `id`, `name`,
`status` and `html_url`. The field is `[]` when GitHub lists no unfinished job
for the run. It is absent when the run has finished, when the run is known only
through its check suite (`"unlisted": true`), and when GitHub did not list the
jobs. The failing steps sit under `runs[].jobs`, in the shape the extract
command prints:

```console
$ cifail wait --ndjson
{"sha":"1c27b08…","status":"completed","conclusion":"failure","elapsed_s":312,
 "runs":[{"id":42,"name":"ci","status":"completed","conclusion":"failure",
          "jobs":[{"name":"build","failed_steps":[{"name":"go test",
                   "excerpts":[{"start_line":40,"reason":"match","lines":["--- FAIL ..."]}]}]}]}],
 "budget":{"limit_bytes":8192,"used_bytes":5100,"omitted_lines":40}}
```

Without `--interval`, `wait` polls less often the longer the runs have been
going, so a long wait costs about 60 GitHub API requests an hour.

If the account's API quota runs out anyway, `wait` does not fail: it sleeps until
GitHub's reset and polls on. A call that has to return before the reset prints
the runs as last seen, with a note saying when the quota resets. The other
commands exit `3`, and the message carries the same time.

A 5xx answer, a lost connection or a timeout does not end the wait either: the
next poll asks again. `wait` exits `3` only when several polls in a row fail that
way; `cifail wait --help` gives the number.

A run is known to be red before its log is downloaded, so `wait` reports it as red
even when the log cannot be fetched. The note says why there are no excerpts:

```console
$ cifail wait --run 42 -R owner/repo
failure · 1 run · 312s · 1c27b08
failure: ci (push) https://github.com/owner/repo/actions/runs/42
  job "build" step 5 "go test"
    failure: Process completed with exit code 1.
note: ci: no log excerpts: GitHub no longer has the logs of run 42 (410 Gone)
```

A bare `cifail` exits `3` for the same run, because the log is all it was asked for.

A red run can be started again after the poll that shows it red, while `wait`
is still reading it. So `wait` asks GitHub about each red run by its id twice:
before it reads the jobs and the log of the run, and once more after it has read
the log of the last red run. When either answer is not the same attempt,
finished and red, `wait` prints no verdict. It waits for the new attempt and
reports how that one ends, as it does for a rerun that the poll itself shows. It
reads no job of the attempt before the attempt has finished. It waits also when
another run of the commit stays red, because a verdict reports runs that have
finished. A rerun after the second answer is not seen: the verdict says how the
run had finished by then. Both questions are only for a run that concluded
`failure`, the kind whose jobs and log `wait` reads. A run that ended red in
another way, such as `cancelled`, is reported as the poll showed it.

The second question costs one request for each red run whose log was read. When
GitHub does not answer it, the verdict stands. After a 5xx answer, a lost
connection, a timeout or a rate limit, `wait` asks again at its next poll, and
if the wait has to end before a poll gets the answer, it ends with that verdict.
After any other failure it prints the verdict at once.

Four tests run the whole command against a scripted GitHub, one for each place
where a rerun can fall:

| Test | The run is started again |
|---|---|
| `TestWaitGoesOnWhenARedRunIsStartedAgain` | before the first question |
| `TestWaitGoesOnWhenARedRunIsStartedAgainWhileItIsRead` | between the two questions, before its jobs or before its log is read |
| `TestWaitGoesOnWhenARedRunIsStartedAgainWhileAnotherIsRead` | after its own log is read, while the log of another red run is read |
| `TestWaitLeavesARunThatFinishedAgainToTheNextPoll` | and has finished green, while the run list still shows the attempt that failed |

The last case was not seen on GitHub. The other three were measured on
2026-12-24 on the runs of
[glyph-livefire#273](https://github.com/akira-toriyama/glyph-livefire/pull/273)
(the first three rows) and
[glyph-livefire#274](https://github.com/akira-toriyama/glyph-livefire/pull/274).
Each run was started again right before the request that the second column
names:

| Target | Started again before the request for | `cifail wait` |
|---|---|---|
| `--run`, the only run | the run, the first time; the attempt was queued at that request | waits 52 seconds for the attempt, then exit `0` |
| `--run`, the only run | the run, the first time; one job of the attempt had failed at that request | waits 85 seconds for the attempt, then exit `1` with the log of that attempt |
| `--sha`, one of three red runs | the run, the first time | waits 57 seconds for the attempt, then exit `1` for the two other runs |
| `--run`, the only run | its jobs | waits 53 seconds for the attempt, then exit `0` |
| `--run`, the only run | its log | waits 98 seconds for the attempt, then exit `1` with the log of that attempt |
| `--sha`, one of three red runs | the log of the next red run, after its own log was read | waits 49 seconds for the attempt, then exit `1` for the two other runs |

After it accepted a rerun, GitHub answered in those measurements:

- **For the run by its id**: `status: queued` and the `run_started_at` of the
  new attempt in all 10 answers below, the first to a request sent right after
  the rerun. `run_attempt` was still the number of the attempt before in 7
  answers, up to 2.1 seconds after the rerun. It was the new number in 3 answers
  1.5 to 1.8 seconds after the rerun, and after 3 reruns in every answer with
  `status: in_progress` in which it was read.
- **For the jobs of the run**: no job, in 5 answers 0.4 to 0.8 seconds after the
  rerun, and the queued jobs of the new attempt 2.2 seconds after it.
- **For the log archive of the run**: an archive and no 404, both times it was
  asked, 0.3 and 0.4 seconds after the rerun. The one that was read held the log
  of the attempt before.

Neither the jobs nor the archive tell that a run was started again, so `wait`
goes by the status of the run, and by the number of the attempt once the run has
finished again.

`wait` judges a workflow by its newest run on the commit. Of the runs that one
event started of one workflow, only the one with the highest run id counts. A
commit keeps every run it ever had: when a label or an edit of the pull request
starts a workflow again on the same commit, the older run stays in the list with
its conclusion. So does a run that the next one cancelled. `wait` does not wait
for an older run, and an older run does not make the verdict red. The note gives
the number of runs left out:

```console
$ cifail wait --pr 42
success · 3 runs · 190s · 1c27b08
success: ci, lint, review-gate
note: 1 older run(s) of this commit are left out: a newer run of the same workflow and event replaced each
```

`cifail --pr`, `cifail flake --pr` and `cifail delta --pr` pick from the same runs.

GitHub decides a merge by the same runs, and so does
[prq](https://github.com/akira-toriyama/prq). prq's
[design doc](https://github.com/akira-toriyama/prq/blob/main/docs/design.md)
holds the measurement of GitHub under "Which checks count". `wait` takes the rule
from prq, so that the two agree about one commit. Both were read on 2026-12-24 on
[glyph-livefire#265](https://github.com/akira-toriyama/glyph-livefire/pull/265).
Its `probe` workflow runs again each time the body of the pull request is edited,
and a word in the body decides whether the run passes:

| The runs of `probe` on the one commit | prq's `state` | `cifail wait` |
|---|---|---|
| one, red | `UNSTABLE` | exit `1` |
| an older red one and a newer one that is queued | not read | waits 54 seconds for the newer one, then exit `0` |
| an older red one and a newer green one | `CLEAN` | exit `0` |
| a red one, a green one and a newest red one | `UNSTABLE`, and names the newest | exit `1`, and names the newest |
| the same, while the green one is re-run | not read | exit `1` after 4 seconds, without waiting for the re-run |

Two pull requests with one head commit share the newest run, on GitHub too: with
[a red `probe`](https://github.com/akira-toriyama/glyph-livefire/pull/266) and
[a newer green one](https://github.com/akira-toriyama/glyph-livefire/pull/267),
prq read `CLEAN` for both. Not measured: one commit on two branches.

`--follow` waits for the run that replaced a cancelled one. With
`cancel-in-progress`, the next push to a branch cancels the runs of the commit
before it, and a plain `wait` on that commit ends with exit `1`. With the flag,
the newest run that the same workflow, event and branch have had since counts in
the place of the cancelled run, and `wait` waits for it:

```console
$ cifail wait --sha f5ada8d --follow -R akira-toriyama/glyph-livefire
success · 2 runs · 183s · f5ada8d
success: probe-follow, probe-steady
note: probe-follow: run 52098594374 was cancelled, and the newest run of its workflow, event and branch counts instead: run 52098649899 of commit e2f1a01
```

Exit `0` then says that the newer run is green, on its own commit, so it is a
flag and not the default: a caller that acts on the commit it named must not
take the result of another commit for it. Line 1 and `sha` name the commit that
was asked for. In JSON the newer run has `instead_of`, the id of the cancelled
run, and `sha`, its own commit. Only a cancelled run gives way. The other runs of
the commit count as they are, and so does a run that failed.

`wait` does not ask who cancelled the run. It goes by whether a newer run is
there. A run that a person cancelled has none until the next push, and neither
has a run that the re-run of an older commit cancelled. `wait` does not go back
to the older commit, which lacks the change that is waited for. It looks for a
newer run for one minute, because GitHub can show a run as cancelled before it
lists the newer one, and then exits `1`.

`--follow` does not go with `--pr`, because the verdict would mix the runs of two
commits of the pull request. After a push, `cifail wait --pr <n>` waits for the
new head commit.

These races were run on glyph-livefire on 2026-12-27, each on a branch whose
workflow has `cancel-in-progress`:

| What happens to the run that `wait --follow` waits for | `cifail wait` |
|---|---|
| a push cancels it, and the next push cancels the run of that one | waits for the third run, then exit `0` |
| a push cancels it, and the run of that push fails | exit `1` with the log of the newer run |
| the re-run of the run before it cancels it | exit `1`, `cancelled`, and the note says that no newer run was found |

In 1 of 3 other pushes there, GitHub showed the run as cancelled about 3 seconds
before the workflow's run list had the newer run.
`TestWaitFollowsTheRunOfTheNextPush` runs the whole command against a scripted
GitHub that lists the newer run late.

The run list GitHub returns for a commit can lag behind the commit's check
suites: a queued run can be missing from it while every listed run is green. So
before `wait` reports a list with nothing left to wait for, it reads the
commit's GitHub Actions check suites. A suite that no listed run reports into
counts as a run named `unlisted run (check suite <id>)`, with the suite's state
and a link to the commit's checks page. It keeps the verdict `pending` until it
completes, and makes the verdict red if it fails. In JSON such a run has
`"unlisted": true` and `"id": 0`. `--run` waits on one run by id and skips the
check. A sha that GitHub does not hold (a commit that was not pushed, or one of
another repository) exits `2`.

`wait --pr` is green only when every check that the base branch requires has
reported. A workflow that never starts leaves no run and no check suite, so the
runs alone can be green while GitHub blocks the merge:

```console
$ cifail wait --pr 336 -R akira-toriyama/glyph-livefire --max-block 1m
missing_checks · 1 run · 169s · 6d1e87e
success: PR #336
note: main requires 7 check(s) that nothing has reported on this commit: bite / bite, lint / lint, zizmor / zizmor, ci / test (ubuntu-latest), ci / test (macos-latest), review-gate / gate, repo-policy / repo-policy; possible reasons: `[skip ci]` in the commit message, a conflict with the base branch, a path or branch filter of the workflow, or a job that has another name now
```

This is
[glyph-livefire#336](https://github.com/akira-toriyama/glyph-livefire/pull/336),
read on 2026-12-29. The commit message has `[skip ci]` in it, and the only run is
the one of CodeQL. The exit code is `1`, and in JSON the names are in
`missing_checks`.

`wait` asks for the required checks when the runs alone would end it with exit
`0`, which includes a pull request without any run. It gives a missing check one
minute to come, because GitHub can list a run late. The minute starts again after
each poll that finds something unfinished on the commit, such as a check of
another service, because a job that waits for others is listed only after they
have ended. A call that ends before the minute is over returns `pending`, and its
note names the missing checks and the unfinished ones. `--timeout` does not end
such a wait, because it counts from the start of an unfinished run: a check that
another service never finishes keeps every call `pending`.
`TestAGreenVerdictNeedsTheRequiredChecks` holds `wait` to this, and
`TestWaitIsNotGreenWithoutTheRequiredChecks` runs the whole command against a
scripted GitHub.

[prq](https://github.com/akira-toriyama/prq) prints the same checks as `MISSING`,
and as `NOT_REPORTED` while another check is unfinished. Like prq, `wait` reads
both branch protection and rulesets, and tells a check by its name alone.

The verdict comes from the runs alone in these cases:

- The pull request is closed or merged.
- The base branch requires no check.
- GitHub answers 403 or 404 for what is required or for what was reported, as it
  does for the rulesets of a private repository of a free account.
- The target is `--sha`, `--run` or the commit of the working directory, because
  a commit does not tell which branch it is for.

The question costs 5 requests, or 3 when the base branch requires no check. It
made a call on a green pull request about 1.6 seconds longer: 3.8 seconds instead
of 2.3, each the median of 6 calls (glyph-livefire#336, 2026-12-29).

One call waits 9 minutes by default, which is under the 10 minutes after which
an agent's shell kills a command. If the runs go on, the call returns `pending`,
and running the same command again continues the wait: the elapsed seconds are
measured from the run's start, so they stay accurate across calls.
`--max-block` sets how long one call waits, for a caller that lets a command run
longer, such as a background job. `--timeout` is another limit: the deadline of
the runs, counted from the start of the earliest unfinished run and not from the
call. A call ends at whichever of the two comes first.
`TestMaxBlockIsHowLongOneCallWaits` holds both limits to this on a clock that
the test moves. On 2026-12-24, on
[run 51595384228](https://github.com/akira-toriyama/glyph-livefire/actions/runs/51595384228)
of glyph-livefire, which has a job that no runner takes, a call without
`--max-block` returned `pending` after 542 seconds, and a call with
`--max-block 11m` after 661.

The least `--max-block` is one minute. `wait` gives a commit that long to list
its first run before it reports that the commit has none (`no_runs`, exit `0`),
and it counts the minute from the start of the call. So a shorter call could
never report `no_runs`, however often it is run again. On 2026-12-24, on a
commit of cifail that has no run (`9e2b56a`, the first commit of pull request
103), a call with `--max-block 1m` returned `no_runs` after 61 seconds.
`TestACallShorterThanTheStartupGraceNeverSaysNoRuns` runs a call of one minute
and a call that is one second shorter.

The targets, the flags and the exit codes: `cifail wait --help`.

## `cifail flake` — rerun or debug?

Faced with a red run, an agent has to decide: is this a flaky failure worth a
rerun, or a real bug worth debugging? Guessing wrong burns a whole session
debugging a flake — or reruns a genuine bug into hiding. `cifail flake <run-id>`
(or `--pr <n>`) returns a 1-shot, **evidence-tiered** verdict for that decision,
from the run/attempt/sibling history — no upload instrumentation, works on a
freshly cloned repo.

```console
$ cifail flake 28083877791 --ndjson
{"verdict":"likely_flaky","confidence":"high",
 "run":{"id":28083877791,"head_sha":"…","run_attempt":2,"workflow":"CI","html_url":"…"},
 "failing_jobs":["test (ubuntu-latest, 20)"],
 "evidence":[{"tier":"same_run_pass_attempt","job_name":"test (ubuntu-latest, 20)",
              "detail":"attempt 1 passed job 'test (ubuntu-latest, 20)'","attempt":1,"html_url":"…"}],
 "base_rate":{"branch":"main","runs":20,"failures":3,"rate":0.15,"window":"last 20 runs on main"},
 "runs_examined":24,"window":{"attempts_examined":1,"siblings_examined":3,"branch_runs":20}}
```

The verdict is honest by construction. It is `likely_flaky` **only** on same-sha
divergence — the same failing job passed on a prior **attempt** of this run, or
on a **sibling** run of the same head sha (matched on workflow **and** event, so
a `push`-vs-`pull_request` behavioral difference isn't mistaken for flakiness).
That is near-proof: same commit, same job, different outcome. Absent it, the
verdict is `insufficient_evidence` — the branch **base rate** is reported for
calibration but never escalates the verdict, and `runs_examined` / `window` tell
the agent how much history actually backed the call.

v1 attributes at the step/job level over REST only; it does not parse
test-level logs.

The flags and the exit codes: `cifail flake --help`.

## `cifail delta` — what changed since the last green run

When a failure is real (see `cifail flake`), the first debugging question is
"what changed since this workflow was last green?". `delta` answers it in one
bounded JSON document: it finds the last green run of the same workflow on the
same branch and reports the commit range (top dirs, lockfiles, workflow
edits), the environment drift no text diff can catch (resolved action SHAs,
runner image — mined from both runs' 'Set up job' logs), and the jobs that
newly fail. When both runs share the same commit it says so loudly
(`same_commit: true`), omits `commit_range`, and points the note at the
environment.

```console
$ cifail delta 28083877791 --ndjson
{"failing":{"run":28083877791,"sha":"abc1234","attempt":1,"url":"…"},"last_green":{"run":28083112345,"sha":"def5678","age_days":2,"url":"…"},"same_commit":false,"commit_range":{"ahead_by":3,"behind_by":0,"files_changed":12,"top_dirs":["src/api (8)",". (2)",".github/workflows (2)"],"lockfiles":[{"path":"go.sum","additions":14,"deletions":9}],"workflow_changes":[{"path":".github/workflows/ci.yml","uses_changed":["actions/setup-node v4→v5"]}]},"environment":{"actions":[{"ref":"actions/checkout@v4","green_sha":"11bd719…","failing_sha":"08c6903…","drifted":true}],"runner":{"green":"ubuntu-24.04/20250601.1.0","failing":"ubuntu-24.04/20250620.2.0","drifted":true}},"jobs":{"newly_failing":["test (ubuntu-latest, 1.26)"]},"budget":{"limit_bytes":4096,"used_bytes":2210,"omitted_items":0}}
```

`--budget-bytes` bounds the variable-length lists. They are trimmed
highest-signal-first, with the drop count in `budget.omitted_items`. A degraded
report has `last_green: null` when the branch has no green history in
retention, and no `environment` when a log archive expired; `note` explains
what is missing.

The flags and the exit codes: `cifail delta --help`.

## Development

```sh
sh scripts/check.sh     # build, vet, go test -race, golangci-lint, govulncheck, smoke
```

## License

[MIT](LICENSE)
