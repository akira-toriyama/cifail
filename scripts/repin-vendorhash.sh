#!/bin/sh
# Canonical standard file managed by fleet-sync (.github/workflows/fleet-sync.yml).
# Do NOT edit per-repo copies — edit THIS file; fleet-sync propagates it to every
# owned, non-fork, non-archived repo whose ROOT carries a flake.nix and a go.sum
# (the probe on its MANIFEST entry). Synced to: scripts/repin-vendorhash.sh
#
# Re-pin flake.nix's vendorHash to the modules this tree vendors, in one command.
#
# A `buildGoModule` flake pins the vendored modules with a fixed-output hash, and
# that hash is nothing dependabot can write: every gomod bump changes go.sum and
# leaves the pin stale, so `nix build` fails until a hand performs the ritual
# (set vendorHash = pkgs.lib.fakeHash, `nix build`, paste the `got:` hash). The
# hub's fleet-repin runs this on each dependabot gomod branch; a session that
# changes go.mod/go.sum by hand, adds the first import of a package or removes
# the last one, runs it before pushing.
#
# The stamps. Two comment lines in flake.nix name what the pinned vendorHash was
# derived from and what a passing `nix build` proved:
#   # go.sum sha256: <sha256 of go.sum>
#   # vendor/modules.txt sha256: <sha256 of the modules.txt that nix vendored>
# go.sum alone does not decide the hash. `go mod vendor` copies only the packages
# that are imported, so the first import of a package whose module is already in
# go.sum changes the vendored tree and leaves go.mod and go.sum as they were. For
# that reason nix could not build furrow's v12 branch from b63debd to c26b327,
# while its go.sum stamp matched. modules.txt lists each vendored module, version
# and package, and is itself a file of the tree that vendorHash hashes. Go 1.26.5
# and 1.27.5 write the same bytes for furrow.
# Only this ritual writes the stamps, and only after that build has passed: a
# stamp written by hand proves nothing. Every re-pin refreshes both where they
# stand; a missing go.sum stamp goes directly above the vendorHash line, and a
# missing modules.txt stamp directly below the go.sum stamp. `--check` compares
# them without nix, so CI can catch a change that was not re-pinned. They are two
# lines because furrow's check-version-lockstep.sh reads the go.sum line too.
#
# A flake.nix stamped before the modules.txt line existed has the go.sum line
# alone. `--check` judges it by go.sum, and says what it cannot see; the default
# re-pins it, which adds the line. The allowance keeps the CI of those repos
# green when fleet-sync ships them this script. Once every one of them has the
# line, a missing one is to become an error here.
#
# Contract:
#   - `--check`: exit 0 when both stamps match the tree and flake.nix's one
#     vendorHash line holds a pinned sha256, else 1 (no go.sum stamp, a stale
#     stamp, not exactly one vendorHash line, a fakeHash left behind, or a
#     modules.txt stamp and no `go` that could judge it); it never calls nix and
#     never writes;
#   - the default: exit 0 and no write when `--check` would pass and neither
#     stamp is missing (`--force` re-derives the hash anyway);
#   - exit 1 with flake.nix byte-identical when nix is absent, flake.nix carries
#     no single vendorHash line, `nix build` fails for any reason other than
#     the expected fixed-output mismatch, or nix vendored other packages than
#     `go mod vendor` does here; a failed build's output is relayed,
#     and the line that decided it comes last (deciding, below). An interrupt
#     (HUP, INT, TERM) before the stamps are written also puts flake.nix back,
#     and the script then dies of that signal, so a caller's loop stops too;
#   - on success flake.nix carries the derived hash and the fresh stamps, and the
#     stamps were written after the final `nix build` with that hash passed;
#   - exit 2 on usage.
# Writes only flake.nix. Needs `nix` with flakes, whose default package is the
# buildGoModule one. `--check` needs `go` instead, and only for a modules.txt
# stamp. Runs from anywhere inside the repo (it cd's to the repo root:
# scripts/..).
set -eu
cd "$(dirname "$0")/.."
# Bytes, not characters: BSD sed aborts on a byte that is not UTF-8 under a
# UTF-8 locale where GNU sed skips the line, and both must judge alike.
export LC_ALL=C

mode=repin
case "$#:${1:-}" in
  0:) ;;
  1:--force) mode=force ;;
  1:--check) mode=check ;;
  *) echo "usage: scripts/repin-vendorhash.sh [--force | --check]" >&2; exit 2 ;;
esac

[ -f flake.nix ] || { echo "✖ no flake.nix at the repo root — nothing to re-pin" >&2; exit 1; }
[ -f go.sum ] || { echo "✖ no go.sum at the repo root — nothing to pin the vendorHash to" >&2; exit 1; }

# sha256 <file>: print the file's sha256. A hasher that fails inside the pipeline
# trips no `set -e`; what it leaves must not become a stamp, so the function
# fails, and `x="$(sha256 f)"` then ends the script.
sha256() {
  if command -v shasum >/dev/null 2>&1; then
    sum="$(shasum -a 256 "$1" | cut -d' ' -f1)"
  else
    sum="$(sha256sum "$1" | cut -d' ' -f1)"
  fi
  printf '%s\n' "$sum" | grep -qx '[0-9a-f]\{64\}' || { echo "✖ could not take ${1##*/}'s sha256 (shasum -a 256 / sha256sum)" >&2; return 1; }
  printf '%s\n' "$sum"
}
gosum="$(sha256 go.sum)"
# Exactly one vendorHash line, whatever it currently holds (a pinned SRI hash,
# or a fakeHash left behind by an interrupted hand ritual): --check and the
# no-op judge that line, and the re-pin rewrites it.
n="$(grep -c '^[[:space:]]*vendorHash = ' flake.nix || true)"
if [ "$n" != 1 ]; then
  echo "✖ flake.nix must carry exactly one 'vendorHash = ' line (found $n)" >&2
  exit 1
fi
stamp="$(sed -n 's/^[[:space:]]*# go\.sum sha256: \([0-9a-f]\{64\}\).*/\1/p' flake.nix | head -1)"
modstamp="$(sed -n 's|^[[:space:]]*# vendor/modules\.txt sha256: \([0-9a-f]\{64\}\).*|\1|p' flake.nix | head -1)"
# A pin is a whole sha256 SRI: 43 base64 characters and one `=`.
current="$(sed -n 's/^[[:space:]]*vendorHash = "\(sha256-[A-Za-z0-9+\/]\{43\}=\)";.*/\1/p' flake.nix | head -1)"
# lib.fakeHash's own value, pasted as a literal, pins nothing either.
[ "$current" != "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" ] || current=""

# From the first write to flake.nix until the stamps are in it, every exit puts
# it back, an interrupt included.
work="$(mktemp -d "${TMPDIR:-/tmp}/repin-vendorhash.XXXXXX")"
orig="$work/flake.nix"
dirty=false
restore() { cp "$orig" flake.nix; }
finish() { [ "$dirty" = false ] || restore; rm -rf "$work"; }
trap finish EXIT
# A signal restores, then kills the script with that same signal: an `exit`
# here would tell a caller's loop that the run ended on its own.
trap 'finish; trap - EXIT HUP; kill -HUP $$' HUP
trap 'finish; trap - EXIT INT; kill -INT $$' INT
trap 'finish; trap - EXIT TERM; kill -TERM $$' TERM

# The sha256 of the modules.txt that `go mod vendor` writes for this tree, or
# nothing when go is absent or fails (its words are in $work/go.log). GOWORK=off:
# go refuses to vendor below a go.work, which nix never sees when it lies above
# the repo. Without a package to vendor, go writes no modules.txt; the empty file
# in its place matches no stamp.
modules=""
if [ "$mode" != check ] || { [ -n "$modstamp" ] && [ "$stamp" = "$gosum" ] && [ -n "$current" ]; }; then
  if GOWORK=off go mod vendor -o "$work/vendor" >"$work/go.log" 2>&1; then
    [ -f "$work/vendor/modules.txt" ] || { mkdir -p "$work/vendor"; : > "$work/vendor/modules.txt"; }
    modules="$(sha256 "$work/vendor/modules.txt")"
  fi
fi

if [ "$mode" != force ] && [ "$stamp" = "$gosum" ] && [ -n "$current" ]; then
  if [ -n "$modstamp" ] && [ "$modstamp" = "$modules" ]; then
    printf 'ok — flake.nix vendorHash stamps already match go.sum and vendor/modules.txt (%s)\n' "$current"
    exit 0
  fi
  if [ -z "$modstamp" ] && [ "$mode" = check ]; then
    printf 'ok — flake.nix vendorHash stamp already matches go.sum (%s)\n' "$current"
    echo "  no '# vendor/modules.txt sha256:' stamp, so the first import of a package from a module already in go.sum goes unseen; to add it: sh scripts/repin-vendorhash.sh (needs nix)"
    exit 0
  fi
fi

if [ "$mode" = check ]; then
  if [ -z "$stamp" ]; then
    echo "✖ flake.nix carries no '# go.sum sha256:' stamp, so nothing shows its vendorHash was derived from this go.sum" >&2
  elif [ "$stamp" != "$gosum" ]; then
    echo "✖ go.sum changed but flake.nix's vendorHash was not re-pinned:" >&2
    printf '  stamped go.sum sha256: %s\n  actual  go.sum sha256: %s\n' "$stamp" "$gosum" >&2
  elif [ -z "$current" ]; then
    echo "✖ flake.nix's vendorHash holds no pinned sha256 (a fakeHash left behind?)" >&2
  elif [ -n "$modules" ]; then
    echo "✖ the imports or go.mod changed what 'go mod vendor' writes, but flake.nix's vendorHash was not re-pinned:" >&2
    printf '  stamped vendor/modules.txt sha256: %s\n  actual  vendor/modules.txt sha256: %s\n' "$modstamp" "$modules" >&2
  elif ! command -v go >/dev/null 2>&1; then
    echo "✖ go is not on PATH — the '# vendor/modules.txt sha256:' stamp in flake.nix can only be judged by 'go mod vendor'" >&2
    echo "  put the go that go.mod names on PATH, then: sh scripts/repin-vendorhash.sh --check" >&2
    exit 1
  else
    cat "$work/go.log" >&2
    echo "✖ 'go mod vendor' failed, so the '# vendor/modules.txt sha256:' stamp in flake.nix went unjudged" >&2
    echo "  fix what go names above, then: sh scripts/repin-vendorhash.sh --check" >&2
    exit 1
  fi
  echo "  re-pin, which also writes the stamps: sh scripts/repin-vendorhash.sh (needs nix)" >&2
  exit 1
fi

if ! command -v nix >/dev/null 2>&1; then
  echo "✖ nix is not on PATH — the vendorHash can only be derived by nix" >&2
  exit 1
fi

# deciding <nix output>: print, last, the one line that says why the build
# failed. fleet-repin keeps only the last lines of this script's output, and
# nix ends a failed build's report with `Output paths:` and a store path: on
# prq#68 (2026-12-11) fleet-repin's log kept those two and lost `go: go.mod
# requires go >= 1.27`. The first `panic:` the builder printed; else its last log line
# (`> …`) that is not one of go test's FAIL / ok / exit-status summaries;
# else, when no builder printed (an evaluation error, a hash mismatch), nix's
# first `error:` line with a message — its last one names a dependent
# derivation. Known limit: nix shows only the builder's last lines, so a
# panic deep in the stack, or a test timeout, has its `panic:` scrolled out
# and ends on a stack frame; go-ci, in a repo that calls it, runs the tests
# in full on the same pull.
deciding() {
  log="$(printf '%s\n' "$1" | sed -n 's/^[[:space:]]*>[[:space:]]*\([^[:space:]].*\)$/\1/p')"
  why="$(printf '%s\n' "$log" | grep '^panic: ' | head -n 1)"
  [ -n "$why" ] || why="$(printf '%s\n' "$log" | grep -Ev '^(FAIL|ok|[?])([[:space:]]|$)|^exit status [0-9]+$' | tail -n 1)"
  if [ -n "$why" ]; then
    printf '  builder: %s\n' "$why" >&2
    return 0
  fi
  why="$(printf '%s\n' "$1" | sed -n 's/^[[:space:]]*error:[[:space:]]*\([^[:space:]].*\)$/\1/p' | head -n 1)"
  [ -z "$why" ] || printf '  nix error: %s\n' "$why" >&2
}

cp flake.nix "$orig"
dirty=true
sed 's/^\([[:space:]]*\)vendorHash = [^;]*;/\1vendorHash = pkgs.lib.fakeHash;/' "$orig" > flake.nix

# The probe build is EXPECTED to fail: a fixed-output derivation built against
# fakeHash reports the real hash as `got:`. Any other failure (eval error, no
# network, a go.mod the vendoring cannot satisfy) carries no `got:` and is the
# caller's to read.
out="$(nix build .# --no-link 2>&1 || true)"
got="$(printf '%s\n' "$out" | sed -n 's/.*got:[[:space:]]*\(sha256-[A-Za-z0-9+\/=]*\).*/\1/p' | head -1)"
# A failure restores flake.nix before it writes a byte: under dash a write to a
# closed pipe kills the script with no EXIT trap. The blank line keeps nix's
# last line out of the three that fleet-repin logs, leaving the deciding line
# the room.
if [ -z "$got" ]; then
  restore
  printf '%s\n\n' "$out" >&2
  echo "✖ nix build printed no 'got: sha256-…' — flake.nix left untouched" >&2
  deciding "$out"
  exit 1
fi

# The pin alone first: the stamps say a build passed, so they wait for one. A
# kill no trap can catch, during this build, leaves the new pin under the old
# stamps or none, which --check rejects unless it passed before the run (a forced
# re-pin, or one that adds the modules.txt stamp). One during the probe leaves the
# fakeHash, which it rejects.
sed "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1vendorHash = \"$got\";|" "$orig" > flake.nix
# goModules is buildGoModule's own vendor tree, the one that $got hashes, and the
# last path printed.
if ! paths="$(nix build .# .#default.goModules --no-link --print-out-paths 2>"$work/nix.log")"; then
  restore
  out="$(cat "$work/nix.log")"
  printf '%s\n\n' "$out" >&2
  echo "✖ the verifying nix build failed — flake.nix left untouched" >&2
  deciding "$out"
  exit 1
fi
vendored="$(printf '%s\n' "$paths" | tail -n 1)/modules.txt"
if [ ! -f "$vendored" ]; then
  restore
  echo "✖ nix vendored no modules.txt ($vendored) — flake.nix left untouched" >&2
  echo "  the stamp needs a default package from buildGoModule without proxyVendor" >&2
  exit 1
fi
vendored="$(sha256 "$vendored")"
# nix builds the files that git tracks, go reads every file. A pin derived
# without a new file's imports is stale the moment that file is committed.
if [ -n "$modules" ] && [ "$modules" != "$vendored" ]; then
  restore
  echo "✖ nix vendored other packages than 'go mod vendor' does here — flake.nix left untouched" >&2
  echo "  nix sees only the files git tracks: git add the new Go files, then run this again" >&2
  exit 1
fi

below=""
[ -n "$modstamp" ] || below="\\
\\1# vendor/modules.txt sha256: $vendored"
if [ -n "$stamp" ]; then
  sed -e "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1vendorHash = \"$got\";|" \
      -e "s|^\([[:space:]]*# vendor/modules\.txt sha256: \)[0-9a-f]\{64\}|\1$vendored|" \
      -e "s|^\([[:space:]]*\)# go\.sum sha256: [0-9a-f]\{64\}\(.*\)|\1# go.sum sha256: $gosum\2$below|" "$orig" > flake.nix
else
  sed -e "s|^\([[:space:]]*# vendor/modules\.txt sha256: \)[0-9a-f]\{64\}|\1$vendored|" \
      -e "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1# go.sum sha256: $gosum$below\\
\1vendorHash = \"$got\";|" "$orig" > flake.nix
fi
dirty=false

if [ "$got" = "$current" ]; then
  printf 're-pinned — vendorHash unchanged (%s); stamps written\n' "$got"
else
  printf 're-pinned — vendorHash %s -> %s; stamps written\n' "${current:-<none>}" "$got"
fi
