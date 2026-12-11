// Package worktree manages git branches and worktrees for Plax instances.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// BranchName returns the git branch name for an instance.
func BranchName(name string) string {
	return "plax/" + name
}

// WorktreeRelPath returns the worktree path relative to repo root.
func WorktreeRelPath(name string) string {
	return filepath.Join(".plax", "worktrees", name)
}

// BranchExists reports whether the instance branch exists.
func BranchExists(repoRoot, name string) bool {
	cmd := exec.Command("git", "show-ref", "--verify", "--quiet", "refs/heads/"+BranchName(name))
	cmd.Dir = repoRoot
	return cmd.Run() == nil
}

// Create creates a git branch (plax/<name>) and adds a worktree at
// .plax/worktrees/<name>. Returns the absolute worktree path.
//
// If sourceRef is empty, branches from the repo root's current HEAD
// (existing behaviour). Otherwise, branches from the resolved commit
// of sourceRef (which should already be resolved by ResolveRef).
func Create(repoRoot, name, sourceRef string) (string, error) {
	branch := BranchName(name)
	relPath := WorktreeRelPath(name)
	absPath := filepath.Join(repoRoot, relPath)

	if BranchExists(repoRoot, name) {
		return "", fmt.Errorf("worktree: branch %q already exists", branch)
	}

	if err := os.MkdirAll(filepath.Dir(absPath), 0755); err != nil {
		return "", fmt.Errorf("worktree: mkdir: %w", err)
	}

	var cmd *exec.Cmd
	if sourceRef == "" {
		cmd = exec.Command("git", "branch", branch)
	} else {
		cmd = exec.Command("git", "branch", branch, sourceRef)
	}
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("worktree: create branch %s: %s", branch, strings.TrimSpace(string(out)))
	}

	cmd = exec.Command("git", "worktree", "add", relPath, branch)
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup := exec.Command("git", "branch", "-D", branch)
		cleanup.Dir = repoRoot
		_ = cleanup.Run()
		return "", fmt.Errorf("worktree: add %s: %s", relPath, strings.TrimSpace(string(out)))
	}

	return absPath, nil
}

// CreateFromCommit creates a plax branch and worktree from an exact commit
// SHA. It rejects anything that is not a full 40-hex SHA so a stacked
// child can never silently fall back to a branch or to repository HEAD.
func CreateFromCommit(repoRoot, name, commit string) (string, error) {
	if !fullSHARx.MatchString(commit) {
		return "", fmt.Errorf("worktree: %q is not a full commit SHA (want 40 hex characters)", commit)
	}
	return Create(repoRoot, name, commit)
}

// fullSHARx matches a complete, unabbreviated Git commit ID.
var fullSHARx = regexp.MustCompile(`^[0-9a-f]{40}$`)

// RefResolution is the outcome of resolving a user-supplied --ref value.
type RefResolution struct {
	// Ref is a git ref or commit accepted by `git branch`. Empty means the
	// caller branches from the repo-root HEAD.
	Ref string

	// Commit is the full 40-hex commit Ref pointed to at resolution time.
	// Set only for PR refs, where the caller prints it. Empty for branch,
	// tag, SHA, and explicit-ref inputs, whose behavior is unchanged.
	Commit string

	// Warning is a non-fatal PR resolution warning, such as a stale local
	// ref after a failed refresh. Empty when clean or for non-PR refs.
	Warning string
}

// fetchTimeout bounds one PR ref fetch. A package variable so tests can
// shrink it; it is not user-configurable. Tests that change it restore the
// previous value and do not run in parallel.
var fetchTimeout = 30 * time.Second

// fetchWaitDelay bounds Wait after the fetch is killed. A remote helper can
// escape the process group and keep the output pipe open; without this,
// CombinedOutput blocks on EOF even after the group kill.
var fetchWaitDelay = 2 * time.Second

// ResolveRef resolves a user-supplied ref string to a git ref that can be
// passed to `git branch <name> <ref>`.
//
//	""                   → {"", "", ""} (caller uses repo-root HEAD)
//	"123" or "pr/123"    → "refs/pull/123/head", always refetched
//	"refs/..."           → verified as-is
//	branch/tag/SHA       → verified via git rev-parse --verify
func ResolveRef(ctx context.Context, repoRoot, ref string) (RefResolution, error) {
	// Step 1: empty string — caller uses repo-root HEAD.
	if ref == "" {
		return RefResolution{}, nil
	}

	// PR number (bare integer or pr/N).
	n := strings.TrimPrefix(ref, "pr/")
	isPR := strings.HasPrefix(ref, "pr/")
	if !isPR {
		// Check if the entire ref is a bare integer.
		if _, err := strconv.Atoi(ref); err == nil {
			isPR = true
			n = ref
		}
	}
	if isPR {
		if _, err := strconv.Atoi(n); err != nil {
			return RefResolution{}, fmt.Errorf("--ref %q: expecting a PR number, got %q", ref, n)
		}
		return resolvePRRef(ctx, repoRoot, n)
	}

	// Explicit refs/ prefix.
	if strings.HasPrefix(ref, "refs/") {
		if !RefExists(repoRoot, ref) {
			return RefResolution{}, fmt.Errorf("ref %q not found", ref)
		}
		return RefResolution{Ref: ref}, nil
	}

	// Branch, tag, or short SHA.
	if RefExists(repoRoot, ref) {
		return RefResolution{Ref: ref}, nil
	}
	if RefExists(repoRoot, "origin/"+ref) {
		return RefResolution{Ref: "origin/" + ref}, nil
	}
	return RefResolution{}, fmt.Errorf("ref %q not found — check the branch name or run 'git fetch'", ref)
}

// resolvePRRef always refreshes refs/pull/N/head. A failed refresh falls
// back to a local ref with a sanitized warning; without a local ref it
// fails before the caller creates any side effect.
func resolvePRRef(ctx context.Context, repoRoot, n string) (RefResolution, error) {
	fetchRef := "refs/pull/" + n + "/head"

	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(fctx, "git", "fetch", "origin", "+"+fetchRef+":"+fetchRef)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	// git fetch spawns a remote helper that inherits the output pipe. Kill
	// the whole process group so a stalled helper cannot hold CombinedOutput
	// open after the timeout or a signal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	cmd.WaitDelay = fetchWaitDelay
	out, fetchErr := cmd.CombinedOutput()

	// A fetch timeout is an ordinary fetch failure; a canceled parent is an
	// aborted up and must never fall back to a stale local ref.
	if ctx.Err() != nil {
		return RefResolution{}, ctx.Err()
	}
	if fetchErr != nil {
		if !RefExists(repoRoot, fetchRef) {
			return RefResolution{}, fmt.Errorf("cannot fetch PR #%s — does the remote have a PR with that number? Try 'gh pr view %s' to confirm: %s", n, n, strings.TrimSpace(string(out)))
		}
		commit, err := resolveCommit(ctx, repoRoot, fetchRef)
		if err != nil {
			return RefResolution{}, err
		}
		return RefResolution{
			Ref:     fetchRef,
			Commit:  commit,
			Warning: fmt.Sprintf("could not refresh PR #%s from origin; using local %s at %s", n, fetchRef, shortCommit(commit)),
		}, nil
	}

	commit, err := resolveCommit(ctx, repoRoot, fetchRef)
	if err != nil {
		return RefResolution{}, err
	}
	return RefResolution{Ref: fetchRef, Commit: commit}, nil
}

// resolveCommit reads a ref under the parent context. The context check
// after the read closes the window between a successful fetch and the
// resolution: a signal there must abort, not return a commit.
func resolveCommit(ctx context.Context, repoRoot, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", ref)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", fmt.Errorf("worktree: resolve %s: %w", ref, err)
	}
	commit := strings.TrimSpace(string(out))
	if !fullSHARx.MatchString(commit) {
		return "", fmt.Errorf("worktree: %s did not resolve to a full commit", ref)
	}
	return commit, nil
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// AddExclude appends a pattern to a linked worktree's local exclude file
// (.git/worktrees/<name>/info/exclude). It never touches the repo's tracked
// .gitignore. The resolve uses --git-path so it lands in the worktree-local
// gitdir in every layout, including --separate-git-dir.
func AddExclude(worktreePath, pattern string) error {
	cmd := exec.Command("git", "rev-parse", "--git-path", "info/exclude")
	cmd.Dir = worktreePath
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("worktree: resolve exclude path: %w", err)
	}
	excludePath := strings.TrimSpace(string(out))

	data, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("worktree: read exclude file: %w", err)
	}
	if bytes.Contains(data, []byte(pattern+"\n")) {
		return nil
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, []byte(pattern+"\n")...)
	if err := os.WriteFile(excludePath, data, 0644); err != nil {
		return fmt.Errorf("worktree: write exclude file: %w", err)
	}
	return nil
}

// Remove removes the worktree and force-deletes the branch.
// Plax owns the branch — unmerged commits are the user's responsibility
// to push before running down.
//
// The branch deletion runs even when worktree removal fails (e.g. the
// worktree was deleted manually): a stranded branch blocks the next create,
// and Down treats a missing worktree as an already-cleaned resource.
func Remove(repoRoot, name string) error {
	relPath := WorktreeRelPath(name)
	branch := BranchName(name)

	var wtErr error
	cmd := exec.Command("git", "worktree", "remove", "--force", relPath)
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		// Prune stale administrative entries so a manually deleted worktree
		// does not wedge future operations.
		prune := exec.Command("git", "worktree", "prune")
		prune.Dir = repoRoot
		_ = prune.Run()
		wtErr = fmt.Errorf("worktree: remove %s: %s", relPath, strings.TrimSpace(string(out)))
	}

	cmd = exec.Command("git", "branch", "-D", branch)
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		branchErr := fmt.Errorf("worktree: delete branch %s: %s", branch, strings.TrimSpace(string(out)))
		return errors.Join(wtErr, branchErr)
	}

	return wtErr
}
