// Package version isolates build identity, overridden at release time via
// -ldflags "-X github.com/akira-toriyama/cifail/internal/version.<Field>=...".
// What the linker did not set, Resolve takes from what the Go toolchain embedded
// in the binary (runtime/debug): the commit and date in a build from a checkout,
// the version in a `go install <module>@<version>`.
package version

import "runtime/debug"

// Set only by the linker. A value written here would go stale.
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Date    string `json:"date,omitempty"`
}

func Resolve() Info {
	info := Info{Version: Version, Commit: Commit, Date: Date}
	if bi, ok := debug.ReadBuildInfo(); ok {
		info = resolve(info, bi)
	}
	return info
}

// resolve fills what the linker did not set from bi. It is split from Resolve
// because a test binary cannot carry the build info of a `go install`.
//
// The module version counts only in a build without VCS stamps, which is what
// `go install <module>@<version>` makes. A build from a checkout stays "dev",
// although Go gives it a module version too: past the tag v1.0.0 that is
// v1.0.1-0.<time>-<commit>, which looks like a release and repeats the stamps.
func resolve(info Info, bi *debug.BuildInfo) Info {
	if info.Commit != "" && info.Date != "" {
		return info
	}
	checkout := false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			checkout = true
			if info.Commit == "" {
				info.Commit = s.Value
			}
		case "vcs.time":
			if info.Date == "" {
				info.Date = s.Value
			}
		}
	}
	// "(devel)" is a build from a directory without VCS stamps.
	if v := bi.Main.Version; info.Version == "dev" && !checkout && v != "" && v != "(devel)" {
		info.Version = v
	}
	return info
}

func (i Info) String() string {
	s := i.Version
	switch {
	case i.Commit != "" && i.Date != "":
		s += " (" + short(i.Commit) + ", " + i.Date + ")"
	case i.Commit != "":
		s += " (" + short(i.Commit) + ")"
	}
	return s
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
