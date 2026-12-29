# CLAUDE.md — cifail

cifail は小さな Go の CLI で、GitHub Actions の run の **失敗した** ログを、量に上限があり信号の濃い形で、agent の
ために取り出す（何をするものか、なぜあるかは [README.md](README.md)）。このファイルは、cifail を編集するときの
作業の契約である。

## architecture（依存の向きは内側）

```
cmd/cifail            → os.Exit(cli.Execute())
internal/cli          → cobra adapter: flags, exit-code contract, JSON output,
                        and the text form of wait's verdict (waittext.go)
internal/collect      → orchestrates gh → extract → model.Result; cuts a failed
                        step out of the job log (steplog.go); names the jobs that the
                        API rate limit of GitHub Actions ended (limit.go)
internal/gh           → GitHub REST (reuses `gh auth token`); resolve run, jobs,
                        annotations, log archive, job log, runs-for-sha, all-jobs/
                        attempt-jobs/branch-runs (for `flake`). IO lives here and ONLY here.
internal/wait         → PURE poll/aggregate/exit logic for the `wait` subcommand;
                        a gh Poller + a Clock are injected (no IO here). The
                        Poller owns the target — every run of a commit, or the
                        one run `--run` names — so wait never learns which.
internal/flake        → PURE flaky-vs-real verdict for the `flake` subcommand;
                        cli gathers an Evidence snapshot (all IO), Decide reasons
                        over it (no IO). The honesty gate lives here.
internal/delta        → PURE input-delta between a failing run and the last
                        green run of the same workflow+branch; cli gathers an
                        Evidence snapshot (all IO), Build reasons over it.
                        Zero-commit pivot + Set-up-job parsing live here.
internal/current      → PURE rule for which runs of one commit count (a newer run of the
                        same workflow+event replaces an older one). gh (`--pr`) and
                        wait both call it.
internal/extract      → PURE budget algorithm + severity ladder (no IO)
internal/model        → JSON output shapes (dependency-free)
internal/core         → exit-code contract + structured Error
internal/version      → build version/commit/date (ldflags-injected, else what Go embedded
                        in the binary: the module version or the VCS stamps)
```

- `internal/extract`、`internal/current`、`internal/model` は純粋で、依存を持たない。予算のロジックをネットワーク
  なしで unit test できるように、そのまま保つ。
- GitHub の IO はすべて `internal/gh` を通す。`cli` から API を呼ばない。

## exit code の契約（安定。script と agent がこれで分岐する）

基本の code（`0` 取り出した · `1` 赤い run が無いか、終わっておらず落ちた job も `cancelled` の job も無い ·
`2` 使い方 · `3` API/IO · `130` 中断）と stderr の error object は、`cifail --help` がユーザーに述べる。`wait`、
`flake`、`delta` は、それぞれの `--help` で自分の code を述べる。定義は `internal/core/errors.go` にある。code を
変えるときは、それを述べる help の文も一緒に変える。下の段落は、各コマンドが結果をその code に対応させる理由を持つ。

素の `cifail --run` は、conclusion が `failure`・`cancelled`・`timed_out`・`startup_failure` の run に `0` を返す
（`gh.ResolveRedRun`）。prq は、この 4 つの check に `cifail --run <id>` を示す。落ちた job が無い run では、`note` に
書く理由が、呼び出し側の求めた答えである。`cancelled` の run では、落ちた job があっても、止められた job の理由を
`note` に書く。ほかの job が止められると落ちる gate の job（dotfiles の `ci-gate`、glyph の `mutations`）の log には、
その理由が無い。`flake` と `delta` は、落ちた job を比べるので、`failure` の run だけを受ける
（`gh.ResolveRun`）。この 2 つは、まだ終わっていない run に `1` を返し、message が `cifail wait --run <id>` を示す。
`124` は返さない。それは `wait` だけの code である。

素の `cifail --run` は、まだ終わっていない run でも、落ちた job か `cancelled` の job があれば `0` を返す。出すのは、
落ちた job と、`note` に書く `cancelled` の job の理由である。prq は、run が終わる前でも、落ちた check と
`CANCELLED` の check に `cifail --run <id>` を示す。時間切れ（`timeout-minutes`）の job は `cancelled` で終わる。
どちらの job もまだ無ければ、`flake` や `delta` と同じ message で `1` を返す。`gh` は、終わっていない run を
`core.UnfinishedRunError` で返し、`collect.Collect` がそれを受けて job を見る。終わっていない run の log の archive は
404 なので、落ちた job の log は job の id で取る。`note` の終わっていない job の数は、GitHub が一覧に出している job を
数えたものである。`needs` でほかの job を待つ job は、その job が終わるまで一覧に出ない（どちらも 2026-12-24 に
glyph-livefire の run 51541689350 と 51541689490 で測定）。

終わっていない run では、落ちた job があっても、`cancelled` の job の理由を `note` に書く。終わった run で書くのは
conclusion が `cancelled` のときだけだが、終わっていない run には、見分けに使う conclusion がまだ無い。prq は、ほかの
check がどうであっても `CANCELLED` の check にこのコマンドを示すので、理由を出さなければ、run が終わるまで答えが
無い。時間切れの job と、そのせいで落ちた gate の job だけの run は、`cancelled` で終わった。だから、run が終わった
後の `note` も同じ理由を書く（2026-12-25 に glyph-livefire で測定。終わっていない run は 51613153333、同じ 2 つの
job で終わった run は 51613153353）。増える request は、名指しする job ごとの 1 つ（`maxCancelledJobs` まで）と、
落ちた job が無い run で `cancelled` の job を探すために job の一覧を読む 1 つである。落ちた job がある run では、
一覧は `note` の数のためにすでに読んでいる。

終わっていない run を読むのは `--run` だけである。`--pr` がそれを選ぶには、終わっていない run ごとに job を聞く
ことになり、落ちた check の run の id は prq がすでに示している。`--branch` は、server が `status=failure` で絞った
一覧から選ぶので、終わっていない run はそこに無い。`wait` は、job が落ちた時点では返らない。落ちた job のために
`1` を返すのは、run が赤で終わってからである。

`--pr` と `--branch` は、どのコマンドでも `failure` の run だけを探す。`--pr` は、head commit の run のうち `wait` が
数えるもの（`internal/current`）から選ぶ。同じ pull request について `wait` や prq と食い違わないためである。
`--branch` は、履歴の中の最後の失敗を探し、その後に緑になったかどうかを見ない。`internal/current` で外すと、答えは
「無い」ではなく、もっと古い失敗になる。

`wait` subcommand は、基本の code に `124` を足す（呼び出し時間か deadline のうちに run が終わらなかった。conclusion が
`pending`=再実行 と `timed_out` を区別する）。`wait` での `1` は、CI の run が赤になったこと（failure/cancelled）か、
pull request の必須の check が報告されないこと（missing_checks）を意味する。`wait` は、exit が 0 でないときも、
`core.Error.Silent` によって verdict を **stdout** に書く（stderr の envelope は無い）。

1 回の呼び出しが待つ長さ（`--max-block`、既定は `wait.DefaultMaxBlock` の 9 分）と、run の deadline（`--timeout`）は
別の上限で、先に来たほうが呼び出しを終える。既定の 9 分は、agent の shell が command を 10 分で切る前に `pending` を
返すための値である。長く待てる呼び出し側だけが `--max-block` を延ばす。`--timeout` の意味は変えない。
`--timeout 120m` を付けて、9 分ごとに返る呼び出しを打ち直す使い方がある。

`--max-block` の下限は、`cli` の `startupGrace`（1 分）である。`wait` が `no_runs` を返すまでに待つ時間と同じ値で、
呼び出しの開始から数える。呼び出しがそれより短いと、run の無い commit に `no_runs` を返せず、打ち直しても毎回
`pending` で終わる。測定は README の「`cifail wait`」にある。

`wait` は、終わらないまま返るとき（`pending` と `timed_out`。どちらも `state.pending` を通る）に、終わっていない run の
job を 1 回だけ聞く（`Poller.Jobs`）。run ごとに request が 1 つ増えるので、poll のたびには聞かない。この request は
呼び出しの上限の後に出る。既定の上限から shell が切るまでは 1 分なので、`cli` の `jobsTimeout` が全体を 10 秒で切る。
聞けなくても verdict と exit code は変えず、`note` に理由を書く。最後の poll が失敗していたら聞かない。verdict の
run はその前の poll のもので、GitHub は答えなかったばかりである。check suite から作った run（`RunState.Unlisted`）は、
id が無いので聞かない。`runs[].unfinished_jobs` は GitHub が答えた run にだけ付き、終わっていない job が一覧に
無ければ `[]` になる。GitHub は、`needs` でほかの job を待つ job を、その job が終わるまで一覧に出さない。名前を出した
job がすべてではないことは、`note` が言う（`wait.needsNote`）。

GitHub の rate limit は、`wait` では exit `3` にならない。`internal/gh` がそれを、reset の時刻を持つ
`core.RateLimitError` として返し、`wait.Run` がその時刻まで sleep する。対象を loop の中で `Poller.Target` を通して
解決するのは、このためである。`--pr` と短い `--sha` も request を使うので、loop の前に出した request は失敗する
ことになる。

5xx、接続の失敗、timeout も、`wait` では 1 回で exit `3` にならない。`internal/gh` がそれを `core.TransientError` として
返し、`wait.Run` が次の poll で聞き直す。続けて `wait.MaxFailedPolls` 回を超えたら exit `3`。判定は `internal/gh`、
続けるかどうかは `internal/wait` が持つ。

赤い run の log だけが取れないときは、exit `3` ではなく `1` にする。赤いことは、log を取る前に分かっているからである。
`collect.CollectPartial` が、取れなかった log の抜粋だけが無い Result と error を並べて返し、`wait` は、その error が
`core.TransientError` なら聞き直し、ほかの error か上限の後なら、その Result で verdict を作る。素の `cifail` は
`collect.Collect` を使い、exit `3` のままにする。log を出すことだけが仕事なので、log の取得に失敗したときの空の抜粋を
exit `0` で返さない。GitHub に log が無い job（archive に無く、id でも 404 か 410）は、取得の失敗ではない。抜粋を空に
して exit `0` で返し、`note` に job の名前を書く。

`wait` は、赤で終わった run が走り直されていたら、verdict を出さずに待ちに戻る。poll は run の一覧を先に読み、赤い run の
job と log をその後に読むので、その間に run が走り直されることがある。`wait` は、赤い run を id で 2 回聞く。1 回目は、
`collect.CollectPartial` が job を読む前である。2 回目は、最後の赤い run の log を読み終えた後に、`collect.Recheck` が
聞く。run ごとに自分の log の直後に聞かないのは、ほかの run の log を読む間の走り直しも拾うためである。どちらかの
答えが「同じ attempt が赤で終わっている」でなければ、`collect` は `core.StartedAgainError` を返す。終わっていない run も、
別の attempt で終わった run も、赤でなく終わった run も同じである。新しい attempt ですでに落ちた job があっても、
その job は読まない。赤い run がほかに残っていても待つ。verdict が報告するのは、終わった run だけである。2 回目の後の
走り直しは見ない。その時点では、run は赤で終わっていた。id で聞くのは、job と log を読む run、つまり conclusion が
`failure` の run だけである。`cancelled` などで赤く終わった run は、一覧のとおりに報告する。

2 回目が 1 回目と比べるのは、status、conclusion、attempt の番号である。走り直しの直後は、job の一覧は空で、log の
archive は前の attempt のものなので、どちらからも走り直しは分からない。番号は status より遅れて変わるので、status を
先に見る。2 回目の request に GitHub が答えないときも、verdict は捨てない。`core.TransientError` と rate limit は、log が
取れなかったときと同じ道で次の poll に聞き直し、ほかの失敗は、その verdict で終わる。`core.StartedAgainError` が包む
error の code は `3` である。`wait` の外に出たら bug で、`wait` の `1` は CI が赤いことを意味する。

`wait` は、走り直された run を、次の poll までは開始時刻の無い run として持つ。手元の開始時刻は落ちた attempt のもので、
`--timeout` をそこから数えると、古い run を走り直しただけで `timed_out` になる。本物の run での測定は README の
「`cifail wait`」にある。

`wait` は、run の一覧だけを信じて待ちを終えることはしない。`head_sha` で絞った一覧は、その commit の queued の run を
落とすことがあり（1 回測定: chord の pull request 245、2026-12-07）、それが緑と読まれた。一覧の run がすべて完了すると、
`wait.Run` は、その commit の GitHub Actions の check suite を Poller に尋ね、一覧に run の無い suite を、終わって
いない run か失敗した run として扱う（`RunState.Unlisted`）。数えるのは `github-actions` app の suite だけである。
ほかの app の suite は、いつまでも queued のままのことがある。

`wait --pr` は、run だけを見れば `0` で終わるところ（`success` と `no_runs`）で、base branch の必須の check のうち、
まだ何も報告していないものを聞く（`gh.MissingChecks`、`wait.waitForChecks`）。始まらなかった workflow は、run の一覧
にも check suite にも跡を残さない。commit メッセージが `[skip ci]` を引用した glyph の pull request 457 では、
CodeQL の run 1 つだけで緑と答えた（2026-12-29）。欠けている check は `Options.StartupGrace` の間だけ待ち、それでも
来なければ `missing_checks`（`1`）で終わる。`124` にしないのは、`124` が打ち直しを求める code で、来ない check には
何度打ち直しても同じ答えになるからである。ほかの check が終わっていない間は、その時間を数えずに待つ。どちらも、prq の
`MISSING`（exit `1`）と `NOT_REPORTED`（exit `2`）の分け方と同じである。check を名前だけで見分けることも prq と
同じで、変えるときは prq と一緒に変える。必須の check は、branch protection の endpoint ではなく branch の endpoint
から読む。前者は admin にしか答えない。403 と 404 は「必須の check が無い」と同じに扱う。無料の account の private
repo では、ruleset の endpoint が 403 を返す。赤い run があるときと、run が終わっていないときは聞かない。答えが
verdict を変えず、request だけが増えるからである。`--sha` と `--run` と既定の対象では聞かない。commit からは、どの
branch に入れる変更かが分からない。

`wait` は、1 つの commit の run のうち、workflow の id と event が同じ run を、id の最も大きい 1 つだけで判定する
（`internal/current`）。label や title の編集は、同じ commit で workflow をもう一度走らせ、GitHub は古い run も持ち
続ける。GitHub の merge の判定と prq（`internal/synth` の `current`）は、新しい run だけを見る。どの run を同じものと
見るかは prq と同じにしてあり、変えるときは prq と一緒に変える。外した run の check suite は「一覧に run の無い
suite」ではないので、`withUnlisted` には外す前の一覧を渡す。

`wait --follow` は、`cancelled` で終わった run の代わりに、同じ workflow・event・branch の最も新しい run を数える
（`wait.follow`、`gh.NewerRun`）。既定にしないのは、`0` が「名指した commit が緑」を意味するからである。poll のたびに
聞き直すので、移った先の run の id は覚えない。続けて取り消されても、打ち直しても、同じ規則で最も新しい run に着く。
見るのは id が大きい run があるかどうかだけで、誰が取り消したかは見ない。人間が取り消した run と、古い commit の run の
走り直しが取り消した run には、id の大きい run が無いので、`cancelled`（`1`）で終わる。古い commit の run には戻らない。
待っている変更が入っていないからである。GitHub は、run を `cancelled` と答えた後で、新しい run を一覧に出すことが
ある。だから、新しい run が無くても `Options.StartupGrace` の間は聞き直し、その間の verdict は `state.logless` に置く。
event も同じでなければならないのは、`internal/current` と同じ理由である。`--pr` とは組み合わせられない。2 つの commit の
run が混ざった verdict になり、`--pr` は打ち直せば新しい head を待つ。測定は README の「`cifail wait`」にある。

`wait` は、既定の出力が JSON ではなくテキストである唯一のコマンドである。呼び出し側は verdict を読んで行動するが、
JSON の形は、読む前に整形し直さなければならない。`--json` / `--ndjson` は、`model.Verdict` をそのまま出力する。
このテキストは interface である。`internal/cli/waittext_test.go` が 1 行ずつ固定しているので、2 つは一緒に変える。

`flake` subcommand は基本の契約を保ち、**両方の** verdict（`likely_flaky` と `insufficient_evidence`）を `0` に対応
させる。判定を出せたことは、成功した出力である。agent は JSON の `verdict` field で分岐する（`extract` が、出せた
Result には何でも `0` を返すのと同じ）。ここでの `1` は、対象の run が赤でなかったか、見つからなかったことを意味する
（`ResolveRun` の soft miss）。verdict ごとに別の code を付けないのは、意図したことである。`1` はすでに「失敗が無い」
（root）と「赤」（`wait`）を意味するので、さらに意味を重ねると `&&` の連鎖が壊れる。再実行か debug かを分ける honesty
gate は `internal/flake` にある。`likely_flaky` になるのは same-sha の食い違いがあるときだけで、base rate がそこへ
引き上げることは決してない。

`delta` subcommand は基本の契約を保つ。出せた report は、どれも `0` で終わる（degraded な report も含む。保持期間の
中に緑の baseline が無い、ログの archive の期限切れ、zero-commit。JSON の `note` が説明する）。だから agent は、exit
code ではなく `last_green` / `same_commit` / `note` で分岐する。`1` は、やはり ResolveRun の soft miss である。
verdict ごとの exit code が無いことも、internal/delta に ExitCode func が無いことも、意図したことである。delta には、
守るべき verdict の enum が無い。

`130` は中断である。`Execute` は `signal.NotifyContext`（SIGINT/SIGTERM）から root ctx を作り、それを `gh`（git/gh は
`exec.CommandContext`、HTTP は `NewRequestWithContext`）と、`wait` の poll loop + 注入された `Clock.Sleep` に通す。
だから Ctrl-C は進行中の作業を取り消し、`130` で終わる（出力なし）。2 回目の Ctrl-C は強制終了する。純粋な
`extract`/`model`/`wait` の package は ctx を受け取るが、やはり IO はしない。

## 慣習

- **commit**: `<:code:>[(<scope>)]<sigil> <subject>`。release の semver を決めるのは、gitmoji ではなく sigil で、
  文法は `glyph.toml` である。subject と本文は英語。
  <https://github.com/akira-toriyama/.github/blob/main/CONTRIBUTING.md> を見る。major version が何のためにあるかは、
  README の「Compatibility」にある。
- **Go**: go.mod の下限は、サポート中の minor にする（EOL の版に固定することは決してしない）。CI は toolchain を
  `go-version-file: go.mod` で解決する。PR の前に `sh scripts/check.sh` を実行する。これは CI の写しである（build、
  vet、`go test -race`、golangci-lint、govulncheck）。
- **fleet が管理するファイル**（`.github/workflows/commit-lint.yml`、`taplo.yml`、`task-lane.yml`、
  `.github/dependabot.yml`）は、fleet-sync が `akira-toriyama/.github` から配る。repo ごとの写しを手で編集しない。
  上書きされる。特に `dependabot.yml` は、上流では actions だけを持つ。`gomod` の項目を書く場所は、ここではなく正本の
  template である。
- **action は SHA で pin する**。Dependabot が追えるように、`# vX.Y.Z` のコメントを付ける。

## release

release は、`main` への push のたびに `release.yml` が作り直す draft を公開すること。tag は、公開のときに GitHub が作る。
**tag を手で push しない。** push しても何も動かず、glyph が次の版を数え始める所だけがずれる。人間が承認するまで
公開しない。確かめ方と公開の手順の正本は、hub の
[docs/go-release.md](https://github.com/akira-toriyama/.github/blob/main/docs/go-release.md)。

release の build は、version/commit/date を ldflags で刻む。checkout と nix の build は `dev` + commit を、`go install` の
build は module の版を報告する（release の文字列を hardcode することは決してしない）。
