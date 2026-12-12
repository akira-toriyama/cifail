#!/bin/sh
# Canonical standard file managed by fleet-sync (.github/workflows/fleet-sync.yml).
# Do NOT edit per-repo copies — edit THIS file; fleet-sync propagates it to every
# owned, non-fork, non-archived repo whose ROOT carries a flake.nix and a go.sum
# (the probe on its MANIFEST entry). Synced to: scripts/repin-vendorhash.sh
#
# Re-pin flake.nix's vendorHash to the go.sum in the tree, in one command.
#
# A `buildGoModule` flake pins the vendored modules with a fixed-output hash, and
# that hash is nothing dependabot can write: every gomod bump changes go.sum and
# leaves the pin stale, so `nix build` fails until a hand performs the ritual
# (set vendorHash = pkgs.lib.fakeHash, `nix build`, paste the `got:` hash). The
# hub's fleet-repin runs this on each dependabot gomod branch; a session that
# changes go.mod/go.sum by hand runs it before pushing.
#
# The stamp. `# go.sum sha256: <sha256 of go.sum>` in flake.nix names the go.sum
# that the pinned vendorHash was derived from and that a passing `nix build`
# proved. Only this ritual writes it, and only after that build has passed: a
# stamp written by hand proves nothing. Every re-pin refreshes it, or adds it
# directly above the vendorHash line when flake.nix has none. `--check` compares
# it to go.sum without nix, so CI can catch a go.sum that changed without a re-pin
# (furrow's check-version-lockstep.sh compares the same line).
#
# Contract:
#   - `--check`: exit 0 when the stamp matches go.sum and flake.nix's one
#     vendorHash line holds a pinned sha256, else 1 (no stamp, a stale stamp,
#     not exactly one vendorHash line, a fakeHash left behind); it never calls
#     nix and never writes;
#   - the default: exit 0 and no write when `--check` would pass (`--force`
#     re-derives the hash anyway);
#   - exit 1 with flake.nix byte-identical when nix is absent, flake.nix carries
#     no single vendorHash line, or `nix build` fails for any reason other than
#     the expected fixed-output mismatch; a failed build's output is relayed,
#     and the line that decided it comes last (deciding, below). An interrupt
#     (HUP, INT, TERM) before the stamp is written also puts flake.nix back,
#     and the script then dies of that signal, so a caller's loop stops too;
#   - on success flake.nix carries the derived hash and the fresh stamp, and the
#     stamp was written after the final `nix build` with that hash passed;
#   - exit 2 on usage.
# Writes only flake.nix. Needs `nix` with flakes (`--check` needs none), run from
# anywhere inside the repo (it cd's to the repo root: scripts/..).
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

if command -v shasum >/dev/null 2>&1; then
  gosum="$(shasum -a 256 go.sum | cut -d' ' -f1)"
else
  gosum="$(sha256sum go.sum | cut -d' ' -f1)"
fi
# A hasher that fails inside the pipeline above trips no `set -e`; what it
# leaves must not become a stamp.
printf '%s\n' "$gosum" | grep -qx '[0-9a-f]\{64\}' || { echo "✖ could not take go.sum's sha256 (shasum -a 256 / sha256sum)" >&2; exit 1; }
# Exactly one vendorHash line, whatever it currently holds (a pinned SRI hash,
# or a fakeHash left behind by an interrupted hand ritual): --check and the
# no-op judge that line, and the re-pin rewrites it.
n="$(grep -c '^[[:space:]]*vendorHash = ' flake.nix || true)"
if [ "$n" != 1 ]; then
  echo "✖ flake.nix must carry exactly one 'vendorHash = ' line (found $n)" >&2
  exit 1
fi
stamp="$(sed -n 's/^[[:space:]]*# go\.sum sha256: \([0-9a-f]\{64\}\).*/\1/p' flake.nix | head -1)"
# A pin is a whole sha256 SRI: 43 base64 characters and one `=`.
current="$(sed -n 's/^[[:space:]]*vendorHash = "\(sha256-[A-Za-z0-9+\/]\{43\}=\)";.*/\1/p' flake.nix | head -1)"
# lib.fakeHash's own value, pasted as a literal, pins nothing either.
[ "$current" != "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" ] || current=""

fresh=false
[ -n "$stamp" ] && [ "$stamp" = "$gosum" ] && [ -n "$current" ] && fresh=true

if [ "$fresh" = true ] && [ "$mode" != force ]; then
  printf 'ok — flake.nix vendorHash stamp already matches go.sum (%s)\n' "$current"
  exit 0
fi

if [ "$mode" = check ]; then
  if [ -z "$stamp" ]; then
    echo "✖ flake.nix carries no '# go.sum sha256:' stamp, so nothing shows its vendorHash was derived from this go.sum" >&2
  elif [ "$stamp" != "$gosum" ]; then
    echo "✖ go.sum changed but flake.nix's vendorHash was not re-pinned:" >&2
    printf '  stamped go.sum sha256: %s\n  actual  go.sum sha256: %s\n' "$stamp" "$gosum" >&2
  else
    echo "✖ flake.nix's vendorHash holds no pinned sha256 (a fakeHash left behind?)" >&2
  fi
  echo "  re-pin, which also writes the stamp: sh scripts/repin-vendorhash.sh (needs nix)" >&2
  exit 1
fi

if ! command -v nix >/dev/null 2>&1; then
  echo "✖ nix is not on PATH — the vendorHash can only be derived by nix" >&2
  exit 1
fi

# From here flake.nix may differ from $orig, and every exit puts it back —
# an interrupt included — except the one after the stamp is written.
orig="$(mktemp "${TMPDIR:-/tmp}/repin-vendorhash.XXXXXX")"
cp flake.nix "$orig"
kept=false
restore() { cp "$orig" flake.nix; }
finish() { [ "$kept" = true ] || restore; rm -f "$orig"; }
trap finish EXIT
# A signal restores, then kills the script with that same signal: an `exit`
# here would tell a caller's loop that the run ended on its own.
trap 'finish; trap - EXIT HUP; kill -HUP $$' HUP
trap 'finish; trap - EXIT INT; kill -INT $$' INT
trap 'finish; trap - EXIT TERM; kill -TERM $$' TERM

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

# The pin alone first: the stamp says a build passed, so it waits for one. A
# kill no trap can catch, during this build, leaves the new pin under the old
# stamp or none, which --check rejects unless that stamp already matched go.sum
# (a forced re-pin). One during the probe leaves the fakeHash, which it rejects.
sed "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1vendorHash = \"$got\";|" "$orig" > flake.nix
if ! out="$(nix build .# --no-link 2>&1)"; then
  restore
  printf '%s\n\n' "$out" >&2
  echo "✖ the verifying nix build failed — flake.nix left untouched" >&2
  deciding "$out"
  exit 1
fi

# A flake without a stamp gets one directly above its vendorHash line, at that
# line's indent.
if [ -n "$stamp" ]; then
  sed -e "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1vendorHash = \"$got\";|" \
      -e "s/^\([[:space:]]*# go\.sum sha256: \)[0-9a-f]\{64\}/\1$gosum/" "$orig" > flake.nix
  stamped="go.sum stamp refreshed"
else
  sed "s|^\([[:space:]]*\)vendorHash = [^;]*;|\1# go.sum sha256: $gosum\\
\1vendorHash = \"$got\";|" "$orig" > flake.nix
  stamped="go.sum stamp added"
fi
kept=true

if [ "$got" = "$current" ]; then
  printf 're-pinned — vendorHash unchanged (%s); %s\n' "$got" "$stamped"
else
  printf 're-pinned — vendorHash %s -> %s; %s\n' "${current:-<none>}" "$got" "$stamped"
fi
