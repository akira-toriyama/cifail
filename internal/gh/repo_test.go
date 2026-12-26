package gh

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/akira-toriyama/cifail/internal/core"
)

func TestParseRemoteURL(t *testing.T) {
	cases := []struct {
		url, owner, repo string
		ok               bool
	}{
		{"https://github.com/akira-toriyama/cifail.git", "akira-toriyama", "cifail", true},
		{"https://github.com/akira-toriyama/cifail", "akira-toriyama", "cifail", true},
		{"git@github.com:akira-toriyama/cifail.git", "akira-toriyama", "cifail", true},
		{"ssh://git@github.com/akira-toriyama/cifail.git", "akira-toriyama", "cifail", true},
		{"https://github.com/akira-toriyama/cifail/", "akira-toriyama", "cifail", true},
		{"https://github.com/akira-toriyama/cifail.git/", "akira-toriyama", "cifail", true},
		{"https://gitlab.com/foo/bar.git", "", "", false},
		{"not a url", "", "", false},

		// An ssh config Host alias for github.com, in each form a remote takes.
		// ssh:// is what url.<base>.insteadOf gives on the PC that reported it.
		{"ssh://git@github.com.akira-toriyama/akira-toriyama/corer.git", "akira-toriyama", "corer", true},
		{"git@github.com.akira-toriyama:akira-toriyama/corer.git", "akira-toriyama", "corer", true},
		{"https://github.com.akira-toriyama/akira-toriyama/corer.git", "akira-toriyama", "corer", true},
		{"git@github.com-work:o/r.git", "o", "r", true},
		{"ssh://git@github.com-work/o/r", "o", "r", true},
		{"https://github.com-work/o/r", "o", "r", true},

		// Other spellings of github.com itself.
		{"ssh://git@ssh.github.com:443/o/r.git", "o", "r", true},
		{"ssh://git@github.com:22/o/r.git", "o", "r", true},
		{"https://x-access-token:secret@github.com/o/r.git", "o", "r", true},
		{"https://GitHub.com/o/r", "o", "r", true},
		{"https://github.com./o/r", "o", "r", true},
		{"github.com:o/r", "o", "r", true},

		// Hosts that are not github.com: cifail would ask api.github.com about
		// another repository of the same name.
		{"https://github.example.com/o/r.git", "", "", false},
		{"git@ghe.corp.example:o/r.git", "", "", false},
		{"https://github.company.com/o/r", "", "", false},
		{"https://notgithub.com/o/r", "", "", false},
		{"https://gitlab.com/github.com/o/r", "", "", false},
		{"git@github.com-:o/r.git", "", "", false},
		{"git@work:o/r.git", "", "", false},

		// Paths that are not exactly owner/repo.
		{"https://github.com/o/r/extra", "", "", false},
		{"https://github.com/o", "", "", false},
		{"https://github.com/", "", "", false},
		{"git@github.com:o", "", "", false},
		{"/srv/git/github.com:o/r", "", "", false},
		{"/srv/git/github.com/o/r.git", "", "", false},
	}
	for _, c := range cases {
		owner, repo, ok := parseRemoteURL(c.url)
		if ok != c.ok || owner != c.owner || repo != c.repo {
			t.Errorf("parseRemoteURL(%q) = (%q, %q, %v), want (%q, %q, %v)",
				c.url, owner, repo, ok, c.owner, c.repo, c.ok)
		}
	}
}

// ResolveRepo reads origin through `git remote get-url`, which applies
// url.<base>.insteadOf: the rule that put an ssh alias in the remote of the
// checkouts that reported the miss, while their configured URL names github.com.
func TestResolveRepoReadsAnAliasThatInsteadOfGives(t *testing.T) {
	dir := gitRepo(t, "ssh://git@github.com/akira-toriyama/corer.git")
	runGit(t, dir, "config", "url.ssh://git@github.com.akira-toriyama/akira-toriyama.insteadOf", "ssh://git@github.com/akira-toriyama")
	if got := runGit(t, dir, "remote", "get-url", "origin"); got != "ssh://git@github.com.akira-toriyama/akira-toriyama/corer.git" {
		t.Fatalf("git remote get-url origin = %q: git did not apply insteadOf, so the test reads nothing", got)
	}

	owner, repo, err := ResolveRepo(context.Background(), "", dir)
	if err != nil || owner != "akira-toriyama" || repo != "corer" {
		t.Errorf("ResolveRepo = (%q, %q, %v), want (akira-toriyama, corer, nil)", owner, repo, err)
	}
}

// A remote cifail cannot read still stops with a usage error that names --repo.
func TestResolveRepoRefusesAnotherHost(t *testing.T) {
	dir := gitRepo(t, "git@ghe.corp.example:o/r.git")

	_, _, err := ResolveRepo(context.Background(), "", dir)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code != core.CodeUsage {
		t.Fatalf("ResolveRepo err = %v, want a usage error", err)
	}
	if want := `could not parse owner/repo from origin remote "git@ghe.corp.example:o/r.git"; pass --repo owner/repo`; ce.Msg != want {
		t.Errorf("message = %q, want %q", ce.Msg, want)
	}
}

// gitRepo makes a repository whose origin is url, out of reach of the user's
// and the system's git config: an insteadOf rule there would rewrite url.
func gitRepo(t *testing.T, url string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "remote", "add", "origin", url)
	return dir
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestParseRepoSpec(t *testing.T) {
	owner, repo, err := parseRepoSpec("akira-toriyama/cifail")
	if err != nil || owner != "akira-toriyama" || repo != "cifail" {
		t.Errorf("parseRepoSpec ok case = (%q, %q, %v)", owner, repo, err)
	}
	for _, bad := range []string{"", "justone", "a/b/c", "/repo", "owner/"} {
		if _, _, err := parseRepoSpec(bad); err == nil {
			t.Errorf("parseRepoSpec(%q) should have errored", bad)
		}
	}
}
