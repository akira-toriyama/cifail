package extract

import "regexp"

// ladderTiers ranks how strongly a line points at the cause of a failure. cifail has
// its own patterns because GitHub's problem matchers miss real ones: setup-go's
// misses `file.go:15: msg` test failures, and Swift has none.
//
// The patterns match too much on purpose: a false positive costs a kept line, a false
// negative loses the error.
var ladderTiers = []*regexp.Regexp{
	// 1: soft signals, kept only if nothing better competes.
	regexp.MustCompile(`(?i)(\bwarning\b|\bdenied\b|\bdeprecated\b|\btimed?\s?out\b|\bskipped\b)`),

	// 2: generic errors, with the kind in front as in `TypeError:` or `runtime_error`. Not
	// `werror` or `thiserror`: a flag or a package name takes budget from the real error.
	regexp.MustCompile(`(?i)((\b|_)(error|exception)\b|(?-i:Error|Exception)\b|\bERR!|\btraceback\b|\bassert(ion)?\b|\bfail(ed|ure|s)?\b|\bunexpected\b|\bnot ok\b)`),

	// 3: test and build failures.
	regexp.MustCompile(`(?i)(--- FAIL|\bFAILED\b|✘|✗|\bcannot find\b|undefined[: ]|undefined (reference|symbol)|compilation (failed|error)|build (failed|error))`),

	// 4: crashes, and the runner's own error marker.
	regexp.MustCompile(`(?i)(panic:|fatal:|fatal error|runtime error:|segmentation fault|sigsegv|sigabrt|##\[error\])`),
}

// ansiCSI matches the escape sequences that color a line. The last byte of one is a
// letter (`\x1b[31m`), so it hides the word boundary in front of a colored `error`.
var ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func Severity(line string) int {
	line = ansiCSI.ReplaceAllString(line, "")
	for tier := len(ladderTiers); tier >= 1; tier-- {
		if ladderTiers[tier-1].MatchString(line) {
			return tier
		}
	}
	return 0
}
