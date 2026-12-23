// Package version carries the build version, overridden at release time via
// -ldflags "-X github.com/akira-toriyama/cifail/internal/version.Version=...".
// Default "dev" means a local/source build (see build.sh / .goreleaser.yaml).
package version

import "runtime/debug"

// Set only by the linker. A value written here would go stale.
var (
	Version = "dev" // release tag, e.g. v0.1.0
	Commit  = ""    // git SHA (goreleaser {{.Commit}} / build.sh)
	Date    = ""    // build timestamp (goreleaser {{.Date}})
)

type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Date    string `json:"date,omitempty"`
}

// Resolve falls back to the VCS stamps Go embeds, so that a plain `go install` build
// can still be told apart.
func Resolve() Info {
	info := Info{Version: Version, Commit: Commit, Date: Date}
	if info.Commit != "" && info.Date != "" {
		return info
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			if info.Commit == "" {
				info.Commit = s.Value
			}
		case "vcs.time":
			if info.Date == "" {
				info.Date = s.Value
			}
		}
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
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
