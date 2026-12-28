package version

import (
	"runtime/debug"
	"testing"
)

// The build infos have the shapes that go1.27.5 embeds, as `go version -m` prints
// them.
func TestResolveFromBuildInfo(t *testing.T) {
	const (
		commit = "710c0a51813db9a9ae70d33c71a784f088ce6fd6"
		date   = "2026-12-28T12:29:40Z"
		pseudo = "v1.0.1-0.20261228122940-710c0a51813d"
	)
	stamps := []debug.BuildSetting{
		{Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: commit},
		{Key: "vcs.time", Value: date},
		{Key: "vcs.modified", Value: "true"},
	}
	source := Info{Version: "dev"}
	released := Info{Version: "1.2.3", Commit: "deadbeef", Date: "2030-12-31T00:00:00Z"}
	nix := Info{Version: "dev", Commit: "710c0a5"}
	cases := []struct {
		name     string
		in       Info
		main     string
		settings []debug.BuildSetting
		want     Info
	}{
		{"go install of a tag", source, "v1.2.3", nil, Info{Version: "v1.2.3"}},
		{"go install of an untagged commit", source, pseudo, nil, Info{Version: pseudo}},
		{"checkout", source, pseudo + "+dirty", stamps, Info{Version: "dev", Commit: commit, Date: date}},
		{"directory without VCS stamps", source, "(devel)", nil, source},
		{"no module version", source, "", nil, source},
		{"nix build, which sets the commit alone", nix, "(devel)", nil, nix},
		{"linker values win", released, "v1.0.0", stamps, released},
		{"linker values win without VCS stamps", released, "v1.0.0", nil, released},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bi := &debug.BuildInfo{Main: debug.Module{Version: c.main}, Settings: c.settings}
			if got := resolve(c.in, bi); got != c.want {
				t.Errorf("resolve() = %+v, want %+v", got, c.want)
			}
		})
	}
}
