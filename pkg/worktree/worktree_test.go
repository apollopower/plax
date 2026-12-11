package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	cmds := [][]string{
		{"git", "init", "-b", "main"},
		{"git", "config", "user.email", "test@test.com"},
		{"git", "config", "user.name", "Test"},
		{"git", "commit", "--allow-empty", "-m", "init"},
	}
	for _, args := range cmds {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
	return dir
}

func TestWorktree_BranchName(t *testing.T) {
	got := BranchName("i1")
	if got != "plax/i1" {
		t.Errorf("BranchName(i1) = %q, want %q", got, "plax/i1")
	}
}

func TestWorktree_WorktreeRelPath(t *testing.T) {
	got := WorktreeRelPath("i1")
	want := filepath.Join(".plax", "worktrees", "i1")
	if got != want {
		t.Errorf("WorktreeRelPath(i1) = %q, want %q", got, want)
	}
}

func TestWorktree_CreateSuccess(t *testing.T) {
	repo := initRepo(t)

	absPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	want := filepath.Join(repo, ".plax", "worktrees", "i1")
	if absPath != want {
		t.Errorf("absPath = %q, want %q", absPath, want)
	}

	if !BranchExists(repo, "i1") {
		t.Error("branch should exist after Create")
	}

	if _, err := os.Stat(absPath); err != nil {
		t.Errorf("worktree dir should exist: %v", err)
	}
}

func TestWorktree_CreateBranchExists(t *testing.T) {
	repo := initRepo(t)

	if _, err := Create(repo, "i1", ""); err != nil {
		t.Fatalf("first Create: %v", err)
	}

	_, err := Create(repo, "i1", "")
	if err == nil {
		t.Fatal("second Create should fail")
	}
}

func TestWorktree_CreateWithRef(t *testing.T) {
	repo := initRepoWithOtherBranch(t)

	absPath, err := Create(repo, "i1", "other")
	if err != nil {
		t.Fatalf("Create with ref: %v", err)
	}

	if !BranchExists(repo, "i1") {
		t.Error("branch plax/i1 should exist")
	}

	// The worktree should be at other's HEAD.
	wtRef, wtCommit, err := WorktreeHead(absPath)
	if err != nil {
		t.Fatalf("WorktreeHead: %v", err)
	}
	if wtRef != "plax/i1" {
		t.Errorf("worktree ref = %q, want plax/i1", wtRef)
	}

	otherCommit := revParse(t, repo, "other")
	if wtCommit != otherCommit {
		t.Errorf("worktree at %s, want other branch's HEAD (%s)", wtCommit, otherCommit)
	}
}

func TestWorktree_CreateWithDetachedRef(t *testing.T) {
	repo := initRepo(t)

	// Get the HEAD commit SHA.
	_, sha, err := HeadRef(repo)
	if err != nil {
		t.Fatalf("HeadRef: %v", err)
	}

	absPath, err := Create(repo, "i1", sha)
	if err != nil {
		t.Fatalf("Create with sha: %v", err)
	}

	// The worktree should be on branch plax/i1 at the given SHA.
	wtRef, wtCommit, err := WorktreeHead(absPath)
	if err != nil {
		t.Fatalf("WorktreeHead: %v", err)
	}
	if wtRef != "plax/i1" {
		t.Errorf("worktree ref = %q, want plax/i1", wtRef)
	}
	if wtCommit != sha {
		t.Errorf("worktree at %s, want %s", wtCommit, sha)
	}
}

func TestWorktree_RemoveSuccess(t *testing.T) {
	repo := initRepo(t)

	absPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := Remove(repo, "i1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if _, err := os.Stat(absPath); !os.IsNotExist(err) {
		t.Error("worktree dir should be removed")
	}

	if BranchExists(repo, "i1") {
		t.Error("branch should be deleted after Remove")
	}
}

func TestWorktree_RemoveMissingWorktreeStillDeletesBranch(t *testing.T) {
	repo := initRepo(t)

	absPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Simulate manual cleanup outside plax: the directory and git's
	// administrative entry are gone, but the branch remains. In this state
	// `git worktree remove` fails — the branch must still be deleted.
	if err := os.RemoveAll(absPath); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	prune := exec.Command("git", "worktree", "prune")
	prune.Dir = repo
	if out, err := prune.CombinedOutput(); err != nil {
		t.Fatalf("prune: %s", out)
	}

	err = Remove(repo, "i1")
	if err == nil {
		t.Error("Remove should report the worktree removal failure")
	}
	if BranchExists(repo, "i1") {
		t.Error("branch should be deleted even when the worktree is already gone")
	}
}

func TestWorktree_BranchExistsFalse(t *testing.T) {
	repo := initRepo(t)
	if BranchExists(repo, "nope") {
		t.Error("BranchExists should return false for missing branch")
	}
}

func TestWorktree_SchemaFilesAtRefMissingRef(t *testing.T) {
	repo := initRepo(t)
	_, err := SchemaFilesAtRef(repo, "nonexistent-ref", "src/db/migrations")
	if err == nil {
		t.Fatal("expected error for missing ref")
	}
}

func TestWorktree_BranchExistsTrue(t *testing.T) {
	repo := initRepo(t)
	if _, err := Create(repo, "i1", ""); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !BranchExists(repo, "i1") {
		t.Error("BranchExists should return true after Create")
	}
}

func TestWorktree_WorktreeHeadNormalBranch(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	ref, commit, err := WorktreeHead(wtPath)
	if err != nil {
		t.Fatalf("WorktreeHead: %v", err)
	}
	if ref != "plax/i1" {
		t.Errorf("ref = %q, want %q", ref, "plax/i1")
	}
	if commit == "" {
		t.Error("commit should not be empty")
	}
}

func TestWorktree_WorktreeHeadDetachedHead(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	cmd := exec.Command("git", "checkout", "--detach", "HEAD")
	cmd.Dir = wtPath
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("checkout --detach: %s", out)
	}

	ref, commit, err := WorktreeHead(wtPath)
	if err != nil {
		t.Fatalf("WorktreeHead: %v", err)
	}
	if ref != "" {
		t.Errorf("ref for detached HEAD should be empty, got %q", ref)
	}
	if commit == "" {
		t.Error("commit should not be empty for detached HEAD")
	}
}

func TestWorktree_WorktreeHeadMissingPath(t *testing.T) {
	_, _, err := WorktreeHead("/nonexistent/path")
	if err == nil {
		t.Fatal("expected error for missing worktree path")
	}
}

// --- ResolveRef tests ---

func TestWorktree_ResolveRefEmpty(t *testing.T) {
	repo := initRepo(t)
	got, err := ResolveRef(context.Background(), repo, "")
	if err != nil {
		t.Fatalf("ResolveRef(\"\"): %v", err)
	}
	if got != (RefResolution{}) {
		t.Errorf("ResolveRef(\"\") = %+v, want zero value", got)
	}
}

func TestWorktree_ResolveRefPRNumber(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "42", "HEAD")
	want := revParse(t, repo, "HEAD")

	got, err := ResolveRef(context.Background(), repo, "42")
	if err != nil {
		t.Fatalf("ResolveRef(\"42\"): %v", err)
	}
	if got.Ref != "refs/pull/42/head" {
		t.Errorf("Ref = %q, want refs/pull/42/head", got.Ref)
	}
	if got.Commit != want {
		t.Errorf("Commit = %q, want %q", got.Commit, want)
	}
	if got.Warning != "" {
		t.Errorf("Warning = %q, want empty", got.Warning)
	}
}

func TestWorktree_ResolveRefPRNumberPrefixed(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "42", "HEAD")
	want := revParse(t, repo, "HEAD")

	got, err := ResolveRef(context.Background(), repo, "pr/42")
	if err != nil {
		t.Fatalf("ResolveRef(\"pr/42\"): %v", err)
	}
	if got.Ref != "refs/pull/42/head" {
		t.Errorf("Ref = %q, want refs/pull/42/head", got.Ref)
	}
	if got.Commit != want {
		t.Errorf("Commit = %q, want %q", got.Commit, want)
	}
}

func TestWorktree_ResolveRefPRRefetchesExistingLocalRef(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "7", "HEAD")
	if _, err := ResolveRef(context.Background(), repo, "7"); err != nil {
		t.Fatalf("first ResolveRef: %v", err)
	}

	newHead := commitEmpty(t, repo, "advance PR head")
	pushPRRef(t, repo, "origin", "7", "HEAD")

	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("second ResolveRef: %v", err)
	}
	if got.Commit != newHead {
		t.Errorf("Commit = %q, want new head %q", got.Commit, newHead)
	}
	if local := revParse(t, repo, "refs/pull/7/head"); local != newHead {
		t.Errorf("local PR ref = %q, want %q", local, newHead)
	}
}

func TestWorktree_ResolveRefPRForcePushReplacesLocalRef(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "7", "HEAD")
	first, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("first ResolveRef: %v", err)
	}

	runGit(t, repo, "commit", "--amend", "-m", "rewritten PR head", "--allow-empty")
	rewritten := revParse(t, repo, "HEAD")
	if rewritten == first.Commit {
		t.Fatal("fixture did not rewrite the commit")
	}
	forcePushPRRef(t, repo, "origin", "7", "HEAD")

	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("second ResolveRef: %v", err)
	}
	if got.Commit != rewritten {
		t.Errorf("Commit = %q, want rewritten head %q", got.Commit, rewritten)
	}
}

func TestWorktree_ResolveRefPRFetchFailureFallsBackToLocal(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "7", "HEAD")
	first, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("first ResolveRef: %v", err)
	}

	missing := filepath.Join(t.TempDir(), "missing-origin")
	runGit(t, repo, "remote", "set-url", "origin", missing)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("fallback ResolveRef: %v", err)
	}
	if got.Commit != first.Commit {
		t.Errorf("Commit = %q, want local %q", got.Commit, first.Commit)
	}
	if !strings.Contains(got.Warning, "could not refresh PR #7 from origin") {
		t.Errorf("Warning = %q, want the fixed fallback sentence", got.Warning)
	}
	if !strings.Contains(got.Warning, first.Commit[:7]) {
		t.Errorf("Warning = %q, want short SHA %q", got.Warning, first.Commit[:7])
	}
	if strings.Contains(got.Warning, "missing-origin") {
		t.Errorf("Warning leaked the remote path: %q", got.Warning)
	}
}

func TestWorktree_ResolveRefPRFallbackWarningSanitized(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "7", "HEAD")
	first, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("first ResolveRef: %v", err)
	}

	fakeGit(t, `
if [ "$1" = "fetch" ]; then
  echo "https://user:sekret@example.invalid/repo" >&2
  echo "TOKEN=sekret" >&2
  exit 1
fi
`)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("fallback ResolveRef: %v", err)
	}
	for _, leak := range []string{"https://", "sekret", "TOKEN", "example.invalid"} {
		if strings.Contains(got.Warning, leak) {
			t.Errorf("Warning leaked %q: %s", leak, got.Warning)
		}
	}
	if !strings.Contains(got.Warning, first.Commit[:7]) {
		t.Errorf("Warning = %q, want short SHA %q", got.Warning, first.Commit[:7])
	}
}

func TestWorktree_ResolveRefPRFetchFailureWithoutLocal(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	missing := filepath.Join(t.TempDir(), "missing-origin")
	runGit(t, repo, "remote", "set-url", "origin", missing)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err == nil {
		t.Fatal("ResolveRef should fail without a local ref")
	}
	if got != (RefResolution{}) {
		t.Errorf("resolution = %+v, want zero value", got)
	}
	if !strings.Contains(err.Error(), "cannot fetch PR #7") {
		t.Errorf("error = %q, want the cannot-fetch message", err)
	}
}

func TestWorktree_ResolveRefPRFetchSucceedsRefUnresolvable(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	fakeGit(t, `
if [ "$1" = "fetch" ]; then exit 0; fi
if [ "$1" = "rev-parse" ] && [ "$2" = "refs/pull/7/head" ]; then
  echo "fatal: bad object" >&2
  exit 1
fi
`)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err == nil {
		t.Fatal("ResolveRef should fail when the fetched ref is unresolvable")
	}
	if got != (RefResolution{}) {
		t.Errorf("resolution = %+v, want zero value", got)
	}
}

func TestWorktree_ResolveRefPRPrefixNonInteger(t *testing.T) {
	repo := initRepo(t)
	runGit(t, repo, "branch", "pr/abc")

	_, err := ResolveRef(context.Background(), repo, "pr/abc")
	if err == nil || !strings.Contains(err.Error(), "expecting a PR number") {
		t.Fatalf("error = %v, want the PR-number error", err)
	}
}

func TestWorktree_ResolveRefPRFetchCancellationNoFallback(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	pushPRRef(t, repo, "origin", "7", "HEAD")
	if _, err := ResolveRef(context.Background(), repo, "7"); err != nil {
		t.Fatalf("seed local ref: %v", err)
	}

	marker := filepath.Join(t.TempDir(), "fetch-started")
	t.Setenv("FAKE_GIT_MARKER", marker)
	fakeGit(t, `
if [ "$1" = "fetch" ]; then
  : > "$FAKE_GIT_MARKER"
  exec sleep 30
fi
`)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var got RefResolution
	var err error
	go func() {
		got, err = ResolveRef(ctx, repo, "7")
		close(done)
	}()
	waitForFile(t, marker)
	cancel()
	<-done

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if got != (RefResolution{}) {
		t.Errorf("resolution = %+v, want zero value (no fallback)", got)
	}
}

func TestWorktree_ResolveRefPRCancellationAfterFetch(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	marker := filepath.Join(t.TempDir(), "rev-parse-started")
	t.Setenv("FAKE_GIT_MARKER", marker)
	fakeGit(t, `
if [ "$1" = "fetch" ]; then exit 0; fi
if [ "$1" = "rev-parse" ] && [ "$2" = "refs/pull/7/head" ]; then
  : > "$FAKE_GIT_MARKER"
  exec sleep 30
fi
`)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var got RefResolution
	var err error
	go func() {
		got, err = ResolveRef(ctx, repo, "7")
		close(done)
	}()
	waitForFile(t, marker)
	cancel()
	<-done

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if got != (RefResolution{}) {
		t.Errorf("resolution = %+v, want zero value", got)
	}
}

func TestWorktree_ResolveRefPRFetchTimeoutFallsBack(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	runGit(t, repo, "update-ref", "refs/pull/7/head", "HEAD")
	want := revParse(t, repo, "refs/pull/7/head")

	old := fetchTimeout
	fetchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })

	fakeGit(t, `
if [ "$1" = "fetch" ]; then exec sleep 30; fi
`)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("timeout fallback: %v", err)
	}
	if got.Commit != want {
		t.Errorf("Commit = %q, want local ref %q", got.Commit, want)
	}
	if got.Warning == "" {
		t.Error("timeout fallback should warn")
	}
}

func TestWorktree_ResolveRefPRFetchKillsHelperProcess(t *testing.T) {
	repo, _ := initRepoWithRemote(t)
	runGit(t, repo, "update-ref", "refs/pull/7/head", "HEAD")
	want := revParse(t, repo, "refs/pull/7/head")

	old := fetchTimeout
	fetchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })

	fakeGit(t, `
if [ "$1" = "fetch" ]; then
  sleep 30 &
  wait
fi
`)

	start := time.Now()
	got, err := ResolveRef(context.Background(), repo, "7")
	if err != nil {
		t.Fatalf("timeout fallback: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("ResolveRef took %s; a helper kept the output pipe open", elapsed)
	}
	if got.Commit != want || got.Warning == "" {
		t.Errorf("got %+v, want local %s with a warning", got, want)
	}
}

func TestWorktree_ResolveRefPRFetchTimeoutWithoutLocal(t *testing.T) {
	old := fetchTimeout
	fetchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })

	repo, _ := initRepoWithRemote(t)
	fakeGit(t, `
if [ "$1" = "fetch" ]; then exec sleep 30; fi
`)

	got, err := ResolveRef(context.Background(), repo, "7")
	if err == nil {
		t.Fatal("ResolveRef should fail on timeout without a local ref")
	}
	if got != (RefResolution{}) {
		t.Errorf("resolution = %+v, want zero value", got)
	}
}

func TestWorktree_ResolveRefNonPRUnchanged(t *testing.T) {
	repo := initRepo(t)
	seedOriginRef(t, repo, "main")
	runGit(t, repo, "tag", "v1")
	_, sha, err := HeadRef(repo)
	if err != nil {
		t.Fatalf("HeadRef: %v", err)
	}

	for _, ref := range []string{"main", "origin/main", "v1", sha, "refs/heads/main"} {
		got, err := ResolveRef(context.Background(), repo, ref)
		if err != nil {
			t.Fatalf("ResolveRef(%q): %v", ref, err)
		}
		if got.Ref != ref {
			t.Errorf("ResolveRef(%q).Ref = %q, want %q", ref, got.Ref, ref)
		}
		if got.Commit != "" || got.Warning != "" {
			t.Errorf("ResolveRef(%q) = %+v, want empty Commit/Warning", ref, got)
		}
	}
}

func TestWorktree_ResolveRefNonPRNoFetch(t *testing.T) {
	repo := initRepo(t)
	runGit(t, repo, "remote", "add", "origin", filepath.Join(t.TempDir(), "missing-origin"))
	seedOriginRef(t, repo, "main")
	runGit(t, repo, "tag", "v1")
	_, sha, err := HeadRef(repo)
	if err != nil {
		t.Fatalf("HeadRef: %v", err)
	}

	log := filepath.Join(t.TempDir(), "fetch.log")
	t.Setenv("FAKE_GIT_LOG", log)
	fakeGit(t, `
if [ "$1" = "fetch" ]; then
  echo "$@" >> "$FAKE_GIT_LOG"
  exit 99
fi
`)

	for _, ref := range []string{"main", "origin/main", "v1", sha, "refs/heads/main"} {
		got, err := ResolveRef(context.Background(), repo, ref)
		if err != nil {
			t.Fatalf("ResolveRef(%q): %v", ref, err)
		}
		if got.Ref != ref {
			t.Errorf("ResolveRef(%q).Ref = %q, want %q", ref, got.Ref, ref)
		}
	}

	data, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read fetch log: %v", err)
	}
	if len(data) > 0 {
		t.Errorf("non-PR resolution ran fetch: %s", data)
	}
}

// --- helpers ---

func initRepoWithOtherBranch(t *testing.T) string {
	t.Helper()
	dir := initRepo(t)

	// Create a second commit and branch "other" at it.
	cmd := exec.Command("git", "commit", "--allow-empty", "-m", "other-commit")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second commit: %s", out)
	}

	cmd = exec.Command("git", "branch", "other")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git branch other: %s", out)
	}

	// Reset main back to the first commit so the branches diverge.
	cmd = exec.Command("git", "reset", "--hard", "HEAD~1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git reset: %s", out)
	}

	return dir
}

func initRepoWithRemote(t *testing.T) (repo, origin string) {
	t.Helper()
	repo = initRepo(t)
	origin = t.TempDir()
	runGit(t, repo, "init", "--bare", origin)
	runGit(t, repo, "remote", "add", "origin", origin)
	runGit(t, repo, "push", "origin", "HEAD:refs/heads/main")
	return repo, origin
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func commitEmpty(t *testing.T, repo, msg string) string {
	t.Helper()
	runGit(t, repo, "commit", "--allow-empty", "-m", msg)
	return revParse(t, repo, "HEAD")
}

func pushPRRef(t *testing.T, repo, remote, n, rev string) {
	t.Helper()
	runGit(t, repo, "push", remote, rev+":refs/pull/"+n+"/head")
}

func forcePushPRRef(t *testing.T, repo, remote, n, rev string) {
	t.Helper()
	runGit(t, repo, "push", "--force", remote, rev+":refs/pull/"+n+"/head")
}

// fakeGit puts a wrapper ahead of PATH that runs body before delegating to
// the real git binary. body can exit or block to simulate fetch failures.
func fakeGit(t *testing.T, body string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body + "\nexec " + fmt.Sprintf("%q", real) + " \"$@\"\n"
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func revParse(t *testing.T, repo, ref string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", ref)
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse %s: %v", ref, err)
	}
	return strings.TrimSpace(string(out))
}

func seedOriginRef(t *testing.T, repo, name string) {
	t.Helper()
	cmd := exec.Command("git", "update-ref", "refs/remotes/origin/"+name, "HEAD")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed origin ref: %s", out)
	}
}

func infoExcludePath(t *testing.T, worktreePath string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--git-path", "info/exclude")
	cmd.Dir = worktreePath
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse --git-path: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func readFileOrEmpty(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestWorktree_CreateFromCommit_BasesBranchAtExactCommit(t *testing.T) {
	repo := initRepo(t)
	if _, err := Create(repo, "parent", ""); err != nil {
		t.Fatalf("Create parent: %v", err)
	}
	// Advance the parent worktree so its HEAD differs from the repo root's.
	cmd := exec.Command("git", "commit", "--allow-empty", "-m", "parent work")
	cmd.Dir = filepath.Join(repo, ".plax", "worktrees", "parent")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit in parent worktree: %s", out)
	}
	parentCommit := revParse(t, filepath.Join(repo, ".plax", "worktrees", "parent"), "HEAD")
	if parentCommit == revParse(t, repo, "HEAD") {
		t.Fatal("fixture setup failed: parent HEAD should differ from repo HEAD")
	}

	wtPath, err := CreateFromCommit(repo, "i1", parentCommit)
	if err != nil {
		t.Fatalf("CreateFromCommit: %v", err)
	}
	_, wtCommit, err := WorktreeHead(wtPath)
	if err != nil {
		t.Fatalf("WorktreeHead: %v", err)
	}
	if wtCommit != parentCommit {
		t.Errorf("child worktree at %s, want parent HEAD (%s)", wtCommit, parentCommit)
	}
	if got := revParse(t, repo, "plax/i1"); got != parentCommit {
		t.Errorf("child branch plax/i1 at %s, want %s", got, parentCommit)
	}
}

func TestWorktree_CreateFromCommit_RejectsMissingCommit(t *testing.T) {
	repo := initRepo(t)
	// A well-formed SHA that exists nowhere in the repository: no fallback
	// to HEAD, no branch, no worktree.
	missing := strings.Repeat("0", 40)
	_, err := CreateFromCommit(repo, "i1", missing)
	if err == nil {
		t.Fatal("CreateFromCommit with a missing commit should fail")
	}
	if BranchExists(repo, "i1") {
		t.Error("missing commit must not create the branch")
	}
	if _, err := os.Stat(filepath.Join(repo, WorktreeRelPath("i1"))); !os.IsNotExist(err) {
		t.Error("missing commit must not create the worktree")
	}
}

func TestWorktree_CreateFromCommit_RejectsNonSHA(t *testing.T) {
	repo := initRepo(t)
	for _, ref := range []string{"main", "HEAD", "abc1234"} {
		if _, err := CreateFromCommit(repo, "i1", ref); err == nil {
			t.Errorf("CreateFromCommit(%q) should reject a non-SHA ref", ref)
		}
	}
	if BranchExists(repo, "i1") {
		t.Error("non-SHA input must not create the branch")
	}
}

func TestWorktree_IsDirty_FiltersDerivedEnvOnly(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	dirty, err := IsDirty(wtPath)
	if err != nil {
		t.Fatalf("IsDirty: %v", err)
	}
	if dirty {
		t.Error("fresh worktree should be clean")
	}

	// The derived .env is plax's own output and must not count as dirt.
	if err := os.WriteFile(filepath.Join(wtPath, ".env"), []byte("PORT=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty, err = IsDirty(wtPath)
	if err != nil {
		t.Fatal(err)
	}
	if dirty {
		t.Error("modified root .env should be filtered as a plax-managed artifact")
	}

	// A nested .env is operator work, not the derived root .env.
	if err := os.MkdirAll(filepath.Join(wtPath, "config"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, "config", ".env"), []byte("TOKEN=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty, err = IsDirty(wtPath)
	if err != nil {
		t.Fatal(err)
	}
	if !dirty {
		t.Error("nested .env should be reported dirty — only the worktree-root .env is plax-managed")
	}
	if err := os.Remove(filepath.Join(wtPath, "config", ".env")); err != nil {
		t.Fatal(err)
	}

	// A modified tracked file is operator work and must count.
	if err := os.WriteFile(filepath.Join(wtPath, ".env.example"), []byte("PORT=9999\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty, err = IsDirty(wtPath)
	if err != nil {
		t.Fatal(err)
	}
	if !dirty {
		t.Error("modified tracked file should be reported dirty")
	}
}

func TestWorktree_AddExclude_AppendsPattern(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	gitignorePath := filepath.Join(repo, ".gitignore")
	before := readFileOrEmpty(t, gitignorePath)

	if err := AddExclude(wtPath, "scratch/"); err != nil {
		t.Fatalf("AddExclude: %v", err)
	}

	data := readFileOrEmpty(t, infoExcludePath(t, wtPath))
	if !strings.Contains(data, "scratch/") {
		t.Errorf("exclude file missing pattern:\n%s", data)
	}
	if got := readFileOrEmpty(t, gitignorePath); got != before {
		t.Errorf("repo .gitignore was modified:\n%q != %q", got, before)
	}
}

func TestWorktree_AddExclude_Idempotent(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := AddExclude(wtPath, "scratch/"); err != nil {
		t.Fatalf("first AddExclude: %v", err)
	}
	excludePath := infoExcludePath(t, wtPath)
	after := readFileOrEmpty(t, excludePath)

	if err := AddExclude(wtPath, "scratch/"); err != nil {
		t.Fatalf("second AddExclude: %v", err)
	}
	if got := readFileOrEmpty(t, excludePath); got != after {
		t.Errorf("second call modified the file:\n%s", got)
	}
}

func TestWorktree_AddExclude_MissingGitDir(t *testing.T) {
	if err := AddExclude(t.TempDir(), "scratch/"); err == nil {
		t.Fatal("expected error for a path that is not a git worktree")
	}
}

func TestWorktree_AddExclude_PreservesExistingEntries(t *testing.T) {
	repo := initRepo(t)
	wtPath, err := Create(repo, "i1", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	excludePath := infoExcludePath(t, wtPath)
	if err := os.WriteFile(excludePath, []byte("existing/\n"), 0644); err != nil {
		t.Fatalf("write exclude file: %v", err)
	}

	if err := AddExclude(wtPath, "scratch/"); err != nil {
		t.Fatalf("AddExclude: %v", err)
	}

	data := readFileOrEmpty(t, excludePath)
	if !strings.Contains(data, "existing/") {
		t.Errorf("existing entry lost:\n%s", data)
	}
	if !strings.Contains(data, "scratch/") {
		t.Errorf("pattern not appended:\n%s", data)
	}
}
