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

	// 2: generic errors.
	regexp.MustCompile(`(?i)(\berror\b|\bexception\b|\btraceback\b|\bassert(ion)?\b|\bfail(ed|ure|s)?\b|\bunexpected\b|\bnot ok\b)`),

	// 3: test and build failures.
	regexp.MustCompile(`(?i)(--- FAIL|\bFAILED\b|✘|✗|\bcannot find\b|undefined[: ]|undefined (reference|symbol)|compilation (failed|error)|build (failed|error))`),

	// 4: crashes, and the runner's own error marker.
	regexp.MustCompile(`(?i)(panic:|fatal:|fatal error|runtime error:|segmentation fault|sigsegv|sigabrt|##\[error\])`),
}

func Severity(line string) int {
	for tier := len(ladderTiers); tier >= 1; tier-- {
		if ladderTiers[tier-1].MatchString(line) {
			return tier
		}
	}
	return 0
}
