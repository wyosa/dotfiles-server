package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGitArgv(t *testing.T) {
	base := []string{"git", "-c", "safe.directory=/home/me/r", "-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=30", "-C", "/home/me/r", "ls-remote", "origin"}
	if got := gitArgv("/home/me/r", "me", 1000, 0, "ls-remote", "origin"); !reflect.DeepEqual(got, append([]string{"runuser", "-u", "me", "--"}, base...)) {
		t.Errorf("root, user repo: %q", got)
	}
	if got := gitArgv("/home/me/r", "", 0, 0, "ls-remote", "origin"); !reflect.DeepEqual(got, base) {
		t.Errorf("root, root repo: %q", got)
	}
	if got := gitArgv("/home/me/r", "", 1000, 1000, "ls-remote", "origin"); !reflect.DeepEqual(got, base) {
		t.Errorf("not root: %q", got)
	}
}

func TestLsRemoteSHA(t *testing.T) {
	out := "aaa\trefs/heads/feature/refs/heads/main\nbbb\trefs/heads/main\n"
	if sha := lsRemoteSHA(out, "refs/heads/main"); sha != "bbb" {
		t.Errorf("sha = %q", sha)
	}
	if sha := lsRemoteSHA("", "refs/heads/main"); sha != "" {
		t.Errorf("empty output: %q", sha)
	}
}

func TestGitErrorLine(t *testing.T) {
	stderr := "git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\n"
	if l := gitErrorLine(stderr); l != "fatal: Could not read from remote repository." {
		t.Errorf("line = %q", l)
	}
	if l := gitErrorLine("warning: x\nother\n"); l != "warning: x" {
		t.Errorf("no fatal: %q", l)
	}
}

func TestDotfilesProblem(t *testing.T) {
	if a := dotfilesProblem(3).Alert; !strings.Contains(a, "3 new commits") || !strings.Contains(a, "dfs update") {
		t.Errorf("alert = %q", a)
	}
	if a := dotfilesProblem(1).Alert; !strings.Contains(a, "1 new commit<") {
		t.Errorf("one = %q", a)
	}
	if a := dotfilesProblem(-1).Alert; !strings.Contains(a, "new commits upstream") {
		t.Errorf("unknown count = %q", a)
	}
	if dotfilesProblem(2).Resolved != "" {
		t.Error("an update must resolve silently")
	}
}

func TestDotfilesStateCache(t *testing.T) {
	var s dotfilesState
	sync := func(f func()) { f() }
	calls := 0
	behind, probeErr := 2, error(nil)
	probe := func() (int, error) { calls++; return behind, probeErr }
	t0 := time.Now()

	out, err := s.check(t0, sync, probe)
	if err != nil || len(out.problems) != 1 || calls != 1 {
		t.Fatalf("first: %+v %v calls %d", out, err, calls)
	}
	behind = 0
	if out, _ = s.check(t0.Add(time.Hour), sync, probe); calls != 1 || len(out.problems) != 1 {
		t.Errorf("within 6h the cached result is served: calls %d, %+v", calls, out)
	}
	// finish() stamps the real time; jump well past it.
	far := time.Now().Add(dotfilesEvery + time.Minute)
	if out, err = s.check(far, sync, probe); calls != 2 || len(out.problems) != 0 || err != nil {
		t.Errorf("after 6h: calls %d, %+v, %v", calls, out, err)
	}

	// Errors are kept (state stays as is) and retried sooner.
	probeErr = errors.New("offline")
	far = time.Now().Add(dotfilesEvery + time.Minute)
	if _, err = s.check(far, sync, probe); err == nil || calls != 3 {
		t.Errorf("error: %v calls %d", err, calls)
	}
	if _, err = s.check(time.Now().Add(dotfilesRetry+time.Minute), sync, probe); calls != 4 {
		t.Errorf("retry after an error: calls %d", calls)
	}

	// Before the first background result: no verdict, state untouched.
	var bg dotfilesState
	var pending func()
	if _, err := bg.check(t0, func(f func()) { pending = f }, probe); !errors.Is(err, errNoResultYet) {
		t.Errorf("pending: %v", err)
	}
	if _, err := bg.check(t0.Add(time.Minute), func(func()) { t.Error("second probe while one runs") }, probe); !errors.Is(err, errNoResultYet) {
		t.Errorf("still pending: %v", err)
	}
	pending()
}

// git runs in dir with a fixed identity.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRepoBehind(t *testing.T) {
	if !hasCommand("git") {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	remote, repo, other := filepath.Join(root, "remote.git"), filepath.Join(root, "repo"), filepath.Join(root, "other")
	gitT(t, root, "init", "-q", "--bare", "-b", "main", remote)
	gitT(t, root, "clone", "-q", remote, other)
	gitT(t, other, "commit", "-q", "--allow-empty", "-m", "one")
	gitT(t, other, "push", "-q", "origin", "HEAD:main")
	gitT(t, root, "clone", "-q", "-b", "main", remote, repo)

	ctx := context.Background()
	git, err := repoGit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := repoBehind(ctx, git); err != nil || n != 0 {
		t.Fatalf("up to date: %d %v", n, err)
	}

	gitT(t, other, "commit", "-q", "--allow-empty", "-m", "two")
	gitT(t, other, "commit", "-q", "--allow-empty", "-m", "three")
	gitT(t, other, "push", "-q", "origin", "HEAD:main")
	if n, err := repoBehind(ctx, git); err != nil || n != -1 {
		t.Errorf("not fetched: %d %v (want -1)", n, err)
	}
	gitT(t, repo, "fetch", "-q")
	if n, err := repoBehind(ctx, git); err != nil || n != 2 {
		t.Errorf("fetched: %d %v (want 2)", n, err)
	}
	gitT(t, repo, "merge", "-q", "--ff-only", "@{upstream}")
	if n, err := repoBehind(ctx, git); err != nil || n != 0 {
		t.Errorf("updated: %d %v", n, err)
	}
	// Local commits that are not pushed yet are not "behind".
	gitT(t, repo, "commit", "-q", "--allow-empty", "-m", "local")
	if n, err := repoBehind(ctx, git); err != nil || n != 0 {
		t.Errorf("ahead: %d %v", n, err)
	}

	gitT(t, repo, "checkout", "-q", "-b", "topic")
	if _, err := repoBehind(ctx, git); err == nil || !strings.Contains(err.Error(), "no upstream") {
		t.Errorf("no upstream: %v", err)
	}
	gitT(t, repo, "checkout", "-q", "--detach")
	if _, err := repoBehind(ctx, git); err == nil || !strings.Contains(err.Error(), "not on a branch") {
		t.Errorf("detached: %v", err)
	}

	gitT(t, repo, "checkout", "-q", "main")
	gitT(t, repo, "remote", "set-url", "origin", filepath.Join(root, "gone.git"))
	if _, err := repoBehind(ctx, git); err == nil || !strings.Contains(err.Error(), "git ls-remote") {
		t.Errorf("unreachable remote: %v", err)
	}

	if _, err := repoGit(filepath.Join(root, "missing")); err == nil {
		t.Error("missing DFS_REPO must be an error")
	}
}
