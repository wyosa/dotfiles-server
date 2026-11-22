package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Update check for the dotfiles-server checkout (DFS_REPO): new commits on
// its upstream branch are reported once, with "dfs update" as the fix.
//
// It only reads. ls-remote asks the remote for the branch tip; the commits
// are counted when they were already fetched. Nothing is written into the
// repository (the service sees /home read-only), and git runs as the
// repository owner, with their SSH keys and git config.

const (
	dotfilesKey   = "dotfiles:behind"
	dotfilesEvery = 6 * time.Hour
	dotfilesRetry = 30 * time.Minute
	gitTimeout    = 60 * time.Second
)

// errNoResultYet keeps a check's alert state until its first background
// result arrives (a restart must neither resolve nor repeat its alert).
var errNoResultYet = errors.New("no result yet")

func dotfilesProblem(behind int) Problem {
	what := "new commits upstream" // not fetched yet: count unknown
	if behind > 0 {
		what = plural(behind, "new commit")
	}
	// No "resolved" message: updating is the expected outcome.
	return Problem{Key: dotfilesKey, Alert: alert("↓", "dotfiles-server update available", what, "dfs update")}
}

// dotfilesState runs the probe in the background at most every
// dotfilesEvery (dotfilesRetry after an error) and serves the last result to
// the monitor in between, so a hanging git never blocks the checks.
type dotfilesState struct {
	mu       sync.Mutex
	running  bool
	known    bool
	next     time.Time
	problems []Problem
	err      error
}

func (s *dotfilesState) check(now time.Time, start func(func()), probe func() (int, error)) (checkOutput, error) {
	s.mu.Lock()
	due := !s.running && !now.Before(s.next)
	if due {
		s.running = true
	}
	s.mu.Unlock()
	if due {
		start(func() {
			behind, err := probe()
			s.finish(time.Now(), behind, err)
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.known {
		return checkOutput{}, errNoResultYet
	}
	return checkOutput{problems: s.problems}, s.err
}

func (s *dotfilesState) finish(now time.Time, behind int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.known = false, true
	s.problems, s.err = nil, err
	if err != nil {
		s.next = now.Add(dotfilesRetry)
		return
	}
	s.next = now.Add(dotfilesEvery)
	if behind != 0 {
		s.problems = []Problem{dotfilesProblem(behind)}
	}
}

func (d *daemon) checkDotfiles(ctx context.Context, _ map[string]Problem) (checkOutput, error) {
	repo := d.cfg.DFSRepo
	return d.dotfiles.check(time.Now(), d.goTask, func() (int, error) {
		git, err := repoGit(repo)
		if err != nil {
			return 0, err
		}
		return repoBehind(ctx, git)
	})
}

// gitRunner runs git with args in the repository and returns its stdout.
type gitRunner func(ctx context.Context, args ...string) (string, error)

// gitArgv builds the git command line for repo: through runuser when we are
// root and the repository belongs to someone else (their keys and config
// apply), directly otherwise. git's own ownership check (safe.directory)
// stays on: a repository whose .git belongs to another user is refused.
func gitArgv(repo, owner string, ownerUID uint32, euid int, args ...string) []string {
	git := append([]string{"git",
		// a stalled HTTPS transfer gives up instead of hanging
		"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=30",
		"-C", repo}, args...)
	if euid == 0 && ownerUID != 0 {
		return append([]string{"runuser", "-u", owner, "--"}, git...)
	}
	return git
}

// gitEnv: never wait for a password or a host key prompt.
var gitEnv = []string{
	"GIT_TERMINAL_PROMPT=0",
	"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=2",
}

func repoGit(repo string) (gitRunner, error) {
	// The owner of .git, not of the work tree: .git/config decides which
	// commands git runs (core.sshCommand, remote.*.uploadpack…).
	uid, err := fileOwner(filepath.Join(repo, ".git"))
	if err != nil {
		return nil, fmt.Errorf("DFS_REPO: %w", err)
	}
	euid, owner := os.Geteuid(), ""
	if euid == 0 && uid != 0 {
		u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
		if err != nil {
			return nil, fmt.Errorf("owner of %s: %w", repo, err)
		}
		owner = u.Username
	}
	return func(ctx context.Context, args ...string) (string, error) {
		return runGit(ctx, args[0], gitArgv(repo, owner, uid, euid, args...))
	}, nil
}

// runGit runs argv (git subcommand sub) and returns its stdout; an error
// carries git's "fatal:" line (or the first line of stderr).
func runGit(ctx context.Context, sub string, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), gitEnv...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := gitErrorLine(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %s", sub, msg)
		}
		return "", fmt.Errorf("git %s: %w", sub, err)
	}
	return stdout.String(), nil
}

func gitErrorLine(stderr string) string {
	first := ""
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "fatal:") {
			return line
		}
		if first == "" {
			first = line
		}
	}
	return first
}

// repoBehind returns how many upstream commits HEAD lacks, -1 when the
// upstream moved to commits that were never fetched (count unknown).
func repoBehind(ctx context.Context, git gitRunner) (int, error) {
	out, err := git(ctx, "symbolic-ref", "-q", "HEAD")
	ref := strings.TrimSpace(out)
	if err != nil || ref == "" {
		return 0, errors.New("dotfiles-server checkout is not on a branch")
	}
	out, err = git(ctx, "for-each-ref", "--format=%(upstream:remotename)%09%(upstream:remoteref)", ref)
	if err != nil {
		return 0, err
	}
	remote, remoteRef, _ := strings.Cut(strings.TrimSpace(out), "\t")
	if remote == "" || remoteRef == "" {
		return 0, fmt.Errorf("%s has no upstream branch", strings.TrimPrefix(ref, "refs/heads/"))
	}
	out, err = git(ctx, "ls-remote", remote, remoteRef)
	if err != nil {
		return 0, err
	}
	tip := lsRemoteSHA(out, remoteRef)
	if tip == "" {
		return 0, fmt.Errorf("%s not found on %s", remoteRef, remote)
	}
	out, err = git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(out) == tip {
		return 0, nil
	}
	if _, err := git(ctx, "cat-file", "-e", tip+"^{commit}"); err != nil {
		return -1, nil
	}
	out, err = git(ctx, "rev-list", "--count", "HEAD.."+tip)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("git rev-list: unexpected output %q", strings.TrimSpace(out))
	}
	return n, nil
}

// lsRemoteSHA picks the object id of exactly ref from `git ls-remote` output
// (patterns match ref tails, so other refs may be listed too).
func lsRemoteSHA(out, ref string) string {
	for _, line := range strings.Split(out, "\n") {
		sha, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && name == ref {
			return sha
		}
	}
	return ""
}
