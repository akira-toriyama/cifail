package gh

import (
	"context"
	"net/url"
	"os/exec"
	"strings"

	"github.com/akira-toriyama/cifail/internal/core"
)

func ResolveRepo(ctx context.Context, spec, dir string) (owner, repo string, err error) {
	if spec != "" {
		return parseRepoSpec(spec)
	}
	remote, gitErr := gitOutput(ctx, dir, "remote", "get-url", "origin")
	if gitErr != nil {
		return "", "", core.Usagef("no --repo given and could not read the git origin remote in %q (%v); pass --repo owner/repo", dir, gitErr)
	}
	owner, repo, ok := parseRemoteURL(remote)
	if !ok {
		return "", "", core.Usagef("could not parse owner/repo from origin remote %q; pass --repo owner/repo", remote)
	}
	return owner, repo, nil
}

func parseRepoSpec(spec string) (string, string, error) {
	spec = strings.TrimSuffix(strings.TrimSpace(spec), ".git")
	parts := strings.Split(spec, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", core.Usagef("--repo must be in owner/repo form, got %q", spec)
	}
	return parts[0], parts[1], nil
}

// parseRemoteURL reads owner/repo from a git remote URL whose host names
// github.com (isGitHubHost), in any of the forms git accepts for it:
// scheme://[user@]host[:port]/owner/repo (https, ssh, git, …) and the scp-like
// [user@]host:owner/repo, each with or without a trailing ".git" or "/". The
// path must be exactly owner/repo: cifail puts it in an API path.
func parseRemoteURL(raw string) (owner, repo string, ok bool) {
	raw = strings.TrimSpace(raw)
	var host, path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", "", false
		}
		host, path = u.Hostname(), u.Path
	} else {
		// git reads [user@]host:path as scp-like only when no "/" comes before
		// the first ":"; anything else is a local path.
		authority, p, found := strings.Cut(raw, ":")
		if !found || strings.Contains(authority, "/") {
			return "", "", false
		}
		host, path = authority[strings.LastIndex(authority, "@")+1:], p
	}
	if !isGitHubHost(host) {
		return "", "", false
	}
	path = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/"), ".git")
	owner, repo, found := strings.Cut(path, "/")
	if !found || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

// isGitHubHost reports whether a remote's host names github.com. That is
// github.com itself, ssh.github.com (GitHub's SSH over port 443), or an ssh
// config Host alias spelled github.com plus "." or "-" and a suffix
// (github.com.work, github.com-work): the names people give each GitHub
// account when they hold more than one, often reached through a
// url.<base>.insteadOf rule, which `git remote get-url` applies. An alias of
// any other spelling needs --repo: only the ssh config, which cifail does not
// read, says where it points.
//
// cifail asks only api.github.com, so every other host, GitHub Enterprise
// included, is refused rather than looked up as a repository of the same
// name on github.com.
func isGitHubHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	switch {
	case h == "github.com", h == "ssh.github.com":
		return true
	case strings.HasPrefix(h, "github.com."), strings.HasPrefix(h, "github.com-"):
		return len(h) > len("github.com.")
	}
	return false
}

func CurrentBranch(ctx context.Context, dir string) (string, error) {
	out, err := gitOutput(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", core.Usagef("could not determine the current branch in %q (%v); pass --branch, --pr, or --run", dir, err)
	}
	branch := strings.TrimSpace(out)
	if branch == "" || branch == "HEAD" {
		return "", core.Usagef("detached HEAD in %q; pass --branch, --pr, or --run", dir)
	}
	return branch, nil
}

func CurrentSHA(ctx context.Context, dir string) (string, error) {
	out, err := gitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", core.Usagef("could not resolve HEAD in %q (%v); pass --sha", dir, err)
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", core.Usagef("empty HEAD in %q; pass --sha", dir)
	}
	return sha, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	// #nosec G204 -- fixed program (`git`) with cifail-controlled subcommands; the
	// only external value is dir (the working directory), passed as a plain argv
	// to `-C`, not through a shell.
	out, err := exec.CommandContext(ctx, "git", full...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
