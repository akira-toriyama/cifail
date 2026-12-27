#!/bin/sh
# check.sh — the full local verification, runnable by you or by Claude Code with
# no TTY. Mirrors what .github/workflows/build.yml enforces in CI. It does not run the
# gates whose scripts are in akira-toriyama/.github: go-bite and go-deadcode (each has
# a page in docs/ there). Like CI (setup-go with go-version-file: go.mod), it leaves
# GOTOOLCHAIN unset so go honors go.mod's `toolchain` line and builds/scans with the
# pinned toolchain. Forcing GOTOOLCHAIN=local instead runs whatever go happens to be
# installed: when the `toolchain` pin is bumped ABOVE it to patch a stdlib vuln (e.g.
# GO-2026-5856 -> go1.26.5), govulncheck would flag the older local stdlib and fail
# here while CI stays green — the opposite of mirroring.
set -eu
cd "$(dirname "$0")/.."

# Module hygiene: fail if go.mod/go.sum are not tidy, and verify the downloaded
# dependencies match go.sum. `-diff` prints the needed changes and exits non-zero
# without touching the files (Go 1.23+), so this is a pure gate under `set -e`.
echo "→ go mod tidy -diff && go mod verify"
go mod tidy -diff
go mod verify

# Needs no nix: only the re-pin itself does.
echo "→ vendorHash stamps (flake.nix re-pinned for this go.sum and these imports)"
sh scripts/repin-vendorhash.sh --check

echo "→ go build"
go build ./...

# -tags live also vets the tests behind that build tag, which call GitHub itself. CI and
# the other steps here do not compile them, so a rename in the code they use would go
# unseen until someone runs them.
echo "→ go vet"
go vet -tags live ./...

echo "→ go test -race"
go test -race ./...

# build.yml gives the reason for -fuzzminimizetime.
echo "→ fuzz smoke (extract budget invariants, 100,000 runs)"
go test -run='^$' -fuzz='^FuzzExtract$' -fuzztime=100000x -fuzzminimizetime=1x ./internal/extract

if command -v golangci-lint >/dev/null 2>&1; then
  echo "→ golangci-lint"
  golangci-lint run ./...
else
  echo "→ golangci-lint (skipped — not installed; CI runs it)"
fi

echo "→ build binary for live checks"
go build -o bin/cifail ./cmd/cifail
BIN="$(pwd)/bin/cifail"

if command -v govulncheck >/dev/null 2>&1; then
  # CI's go-vuln reusable scans BOTH the source (call-graph reachability) and the
  # compiled binary (-mode binary); mirror both so a binary-only vuln that source
  # mode misses can't pass locally.
  echo "→ govulncheck ./... (source)"
  govulncheck ./...
  echo "→ govulncheck -mode binary"
  govulncheck -mode binary "$BIN"
else
  echo "→ govulncheck (skipped — not installed; CI runs it)"
fi

echo "→ smoke: version / --version / --help / usage errors"
"$BIN" version >/dev/null
"$BIN" version --ndjson >/dev/null # subcommand must own --ndjson (else exit 2)
"$BIN" --version >/dev/null
"$BIN" --help >/dev/null
# a bad flag must exit 2 (usage), not crash
if "$BIN" --budget-bytes -1 --repo x/y --run 1 >/dev/null 2>&1; then
  echo "  expected a usage error for --budget-bytes -1" >&2
  exit 1
fi
echo "✓ all checks passed"
