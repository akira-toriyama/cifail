package delta

import (
	"regexp"
	"strings"
)

// ActionResolution is a ref and the sha it resolved to when the run started. A
// floating tag that moved shows only here: the repository has no diff for it.
type ActionResolution struct {
	Ref string // e.g. "actions/checkout@v4"
	SHA string
}

type Setup struct {
	Actions []ActionResolution
	Runner  string // "image/version" (e.g. "ubuntu-24.04/20250601.1.0"); "" if absent
}

var (
	tsPrefix   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z\s?`)
	downloadRe = regexp.MustCompile(`^Download action repository '([^']+)' \(SHA:([0-9a-fA-F]+)\)`)
	imageRe    = regexp.MustCompile(`^\s*Image:\s*(\S+)`)
	versionRe  = regexp.MustCompile(`^\s*Version:\s*(\S+)`)
)

// ParseSetup takes a Version: line only after an Image: line. The runner agent prints
// a version too, and it comes first.
func ParseSetup(text string) Setup {
	var s Setup
	image, version := "", ""
	for _, line := range strings.Split(text, "\n") {
		line = tsPrefix.ReplaceAllString(line, "")
		if m := downloadRe.FindStringSubmatch(line); m != nil {
			s.Actions = append(s.Actions, ActionResolution{Ref: m[1], SHA: m[2]})
			continue
		}
		if image == "" {
			if m := imageRe.FindStringSubmatch(line); m != nil {
				image = m[1]
			}
			continue
		}
		if version == "" {
			if m := versionRe.FindStringSubmatch(line); m != nil {
				version = m[1]
			}
		}
	}
	switch {
	case image != "" && version != "":
		s.Runner = image + "/" + version
	case image != "":
		s.Runner = image
	}
	return s
}
