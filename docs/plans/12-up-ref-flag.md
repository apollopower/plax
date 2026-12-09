# Plan 12 — `plax up` start point: `--ref` flag

> **Superseded in part by [Plan 25](25-up-ref-refresh.md).** This plan's
> original implementation fetched `refs/pull/N/head` only when it was absent
> locally. Plan 25 makes every PR resolution refetch the current head, prints
> the resolved commit, and warns when an offline fallback uses a stale local
> ref. The rest of this document records the original design.

## Objective

Add a `--ref` flag to `plax up` so an instance can be built from a
branch, tag, PR, or commit SHA instead of always branching from the
repo root's current HEAD. This enables the most common reason to create
a parallel environment — reviewing someone else's change — without
requiring manual `git fetch` and `git checkout --detach` in the
worktree.

---

## Package layout

```
cmd/plax/main.go              # Add --ref to UpCmd; thread into runUp → instance.Up
pkg/instance/
  up.go                       # Pass sourceRef to worktree.Create
  instance.go                 # Deps gets SourceRef field
  instance_test.go            # Add --ref test cases
pkg/worktree/
  worktree.go                 # Create gains sourceRef param; resolve PR refs
  git.go                      # No changes (RefExists, HeadRef already present)
  worktree_test.go            # Tests for branch-from-ref, PR resolution
pkg/registry/
  registry.go                 # InstanceRecord gets SourceRef field
cmd/plax/
  e2e_test.go                 # E2E with --ref flag
docs/plans/
  index.md                    # Add plan 12 to phase table
```

---

## Type specifications

### `cmd/plax/main.go`

```go
type UpCmd struct {
    Name  string `arg:"" help:"Instance name (e.g. i1)"`
    Root  string `name:"root" short:"r" type:"path" default:"." help:"Repo root directory"`
    PgURL string `name:"pg-url" type:"string" optional:"" help:"Postgres connection DSN (overrides blueprint env)"`
    Ref   string `name:"ref" short:"R" optional:"" help:"Branch, PR number, tag, or commit SHA to branch from (default: current HEAD)"`
}
```

`--ref` accepts:
- A branch name: `main`, `feature/foo`, `origin/bar` — branch from the tip
  of that ref. Plax resolves it via `git rev-parse --verify <ref>` before
  creating the branch.
- A PR number: `3861` or `pr/3861` — resolves to `refs/pull/<N>/head`.
  Prefix `pr/` is optional; bare integers are treated as PR numbers.
- A tag: `v1.2.3` — resolves via `git rev-parse --verify`.
- A commit SHA: `abc1234` — resolves via `git rev-parse --verify`.
- An explicit ref: `refs/pull/3861/head`, `refs/tags/v1.2.3` — passes
  through to git unmodified.

### `pkg/instance/instance.go`

```go
type Deps struct {
    Blueprint *blueprint.Blueprint
    Registry  *registry.Registry
    Pool      *portpool.PortPool
    BM        BaseManager
    Docker    DockerDriver
    RepoRoot  string
    SourceRef string   // NEW: ref to branch from (empty = repo-root HEAD)
}
```

### `pkg/registry/registry.go`

```go
type InstanceRecord struct {
    // ... existing fields unchanged ...
    SourceRef  string `json:"source_ref,omitempty"`   // NEW: the --ref value used at creation
}
```

Stored for provenance. When the user runs `plax status`, the source ref
appears in the drift report — an instance created from a PR can report
"ahead 3 of main, behind 0 (from PR #3861)" instead of silently claiming
to be up to date with main.

### `pkg/worktree/worktree.go`

```go
// Create creates a git branch (plax/<name>) and adds a worktree at
// .plax/worktrees/<name>.
//
// If sourceRef is empty, branches from the repo root's current HEAD
// (existing behaviour). Otherwise, branches from the resolved commit
// of sourceRef.
//
// sourceRef is resolved by ResolveRef before branch creation. The
// resolution step runs a forced git fetch for PR refs so the current
// head is used even when the ref already exists locally (Plan 25).
// Plan 25 routes --ref creation through CreateFromCommit, so this
// signature remains for the no-ref path.
func Create(repoRoot, name, sourceRef string) (string, error)

// ResolveRef resolves a user-supplied ref. Plan 25 replaced the original
// (string, error) result with (RefResolution, error), added a context for
// cancellation-aware fetches, and surfaces a stale-local-PR warning. See
// docs/plans/25-up-ref-refresh.md for the current contract.
func ResolveRef(ctx context.Context, repoRoot, ref string) (RefResolution, error)
```

---

## Algorithms

### Ref resolution in `ResolveRef`

```
ResolveRef(repoRoot, ref):
  See plan 25, "Algorithms → Ref resolution", for the current contract.
  PR refs are force-fetched on every resolution, the resolved commit is
  returned, and a failed refresh falls back to an existing local ref with
  a warning. The original skip-if-present steps in this plan are historical.
```

### Create changes

The `Create` signature changes from `Create(repoRoot, name string)` to
`Create(repoRoot, name, sourceRef string)`. When `sourceRef` is non-empty
and already resolved by the caller:

```go
func Create(repoRoot, name, sourceRef string) (string, error) {
    // ... same preamble ...

    if sourceRef == "" {
        cmd = exec.Command("git", "branch", branch)
    } else {
        cmd = exec.Command("git", "branch", branch, sourceRef)
    }
    cmd.Dir = repoRoot
    // ... same error handling ...
}
```

⚠ If `sourceRef` is a commit SHA (not a named ref), `git branch <name>
   <sha>` creates the branch at that commit. The branch is still named
   `plax/<name>`. This is fine — the worktree gets checked out at that
   commit, and the user can later check out branches inside it.

⚠ `BaseRef`/`BaseCommit` are not always the repo root's HEAD. In current
   `up.go`, an instance started with `--ref` records `BaseRef = ResolvedRef`
   and `BaseCommit` = the worktree's HEAD at creation; only an instance
   without `--ref` or `--parent` falls back to `HeadRef(deps.RepoRoot)`.
   `SourceRef` still records the user's original input. The record therefore
   carries "built from PR #3861 at 6a89294" (or the parent's exact HEAD for a
   stacked child); status uses the live PR head for code drift while
   `BaseCommit` preserves the booted commit. Plan 25 relies on `BaseCommit`
   carrying the resolved start commit.

### Up changes

> **Historical:** the snippets below show the original implementation. Plan
> 25 replaces the `ResolveRef` string result with `RefResolution`, adds
> `Deps.ResolvedCommit`, and creates the branch from that commit. Treat the
> code below as a record, not the current contract.

In `runUp` (`cmd/plax/main.go`, line 385):

```go
func runUp(cmd UpCmd) error {
    // ... existing setup ...

    resolvedRef, err := worktree.ResolveRef(cmd.Root, cmd.Ref)
    if err != nil {
        return err
    }
    deps.Deps.SourceRef = cmd.Ref  // original user input, for the record
    deps.Deps.ResolvedRef = resolvedRef  // the git ref to pass to Create

    return instance.Up(ctx, deps.Deps, cmd.Name)
}
```

⚠ `ResolveRef` may run `git fetch`. This is the only step in `up` that
   talks to a remote. A network failure here should fail `up` before any
   side effects are created (the call happens in `runUp`, before
   `instance.Up` which creates the branch/worktree).

In `instance.Up` (`pkg/instance/up.go`, line 82):

```go
worktreePath, err := worktree.Create(deps.RepoRoot, name, deps.SourceRef)
```

In the registry record (line 293):

```go
SourceRef:  deps.SourceRef,  // NEW
BaseRef:    baseRef,
BaseCommit: baseCommit,
```

`BaseRef`/`BaseCommit` are provenance for the instance's start point: the
resolved `--ref` (or the parent's exact HEAD for `--parent`) and worktree
HEAD when one was used, or the repo-root HEAD for a plain `up`. They are not
a live description of the worktree's current HEAD.

---

## CLI specification

### `plax up <name> --ref <ref>`

| Aspect | Value |
|---|---|
| Args | `<name>` — instance name (required) |
| Flags | `--root <path>` (optional), `--pg-url <dsn>` (optional), `--ref <ref>` (optional) |
| Default | No `--ref` → branch from repo-root HEAD (unchanged from today) |
| Exit 0 | Instance created from specified ref |
| Exit 1 | Ref resolution fails (ref not found, fetch failed, invalid PR number) |
| Stderr | "creating branch and worktree from <ref> @ <short sha>…" when `--ref` is used (Plan 25 adds the resolved commit) |
| Summary | No change — the summary already prints the branch name (`plax/<name>`). The worktree sits at the source ref's commit. |

### `--ref` argument format

```
plax up r3861 --ref 3861
plax up r3861 --ref pr/3861
plax up r3861 --ref mg/fix-foo
plax up r3861 --ref abc1234
plax up r3861 --ref v2.0.0
plax up r3861 --ref refs/pull/3861/head
plax up r3861                  # same as today
```

---

## Error handling

| Failure mode | Detection | Behavior |
|---|---|---|
| Missing `--ref` value | `--ref ""` | Branch from repo-root HEAD (unchanged). |
| PR number not an integer | `strconv.Atoi` fails | `"--ref 38a6: expecting a PR number, got '38a6'"`. Exit 1. |
| PR fetch fails | `git fetch origin +refs/pull/N/head:refs/pull/N/head` exits non-zero | Local ref present → warn with its SHA and proceed (Plan 25); no local ref → `"cannot fetch PR #N — check that 'origin' is configured and reachable and that a PR with that number exists"`, with no git output. Exit 1. |
| Named ref not found | Both `git rev-parse <ref>` and `git rev-parse origin/<ref>` fail | `"ref <ref> not found — check the branch name or run 'git fetch'"`. Exit 1. |
| Explicit ref not found | `git rev-parse --verify refs/...` fails | `"ref <ref> not found"`. Exit 1. |
| Branch already exists | `git branch <name>` fails (same as today) | Same error as today. Plan 25 resolves the ref before `up` checks existence, so a forced PR fetch can happen before the collision error; move the check earlier if avoiding that matters. |
| Instance already exists in registry | `GetInstance` returns true | Same error as today, also after ref resolution. |
| Worktree in detached HEAD state | `git branch <sha>` succeeds, worktree HEAD is a bare commit | Normal operation. `SourceRef` in the registry records the original ref. `WorktreeHead` returns `ref=""` for detached HEAD (existing behaviour per plan 10). |
| --ref combined with Ctrl-C | SIGINT during `git fetch` or `git branch` | Rollback. `git fetch` to a local ref under `refs/pull/` is safe to leave behind; Plan 25 refreshes it on the next `up` rather than skipping the fetch. |

---

## Tests

### Unit tests

> **Historical:** these names and signatures predate Plan 25. The current
> result type and test list live in `25-up-ref-refresh.md`.

**`pkg/worktree/worktree_test.go`:**

- `TestResolveRef_Empty` — `""` → `""`.
- `TestResolveRef_PRNumber` — `"3861"` → `"refs/pull/3861/head"` (with fetch mock or real fetch on an open source repo).
- `TestResolveRef_PRNumberPrefixed` — `"pr/3861"` → same result.
- `TestResolveRef_BranchName` — `"main"` → verified via `git rev-parse --verify main` (works in any git repo).
- `TestResolveRef_OriginBranch` — `"origin/main"` → verified.
- `TestResolveRef_Tag` — tag present → verified.
- `TestResolveRef_CommitSHA` — short SHA → resolved.
- `TestResolveRef_ExplicitRef` — `"refs/heads/main"` → verified.
- `TestResolveRef_NotFound` — nonexistent ref → error.
- `TestResolveRef_BareIntegerFetched` — PR reference not in local repo → `git fetch` runs (skip if no remote; use a temp repo with a pre-seeded `refs/pull/N/head`).
- `TestCreate_WithRef` — `Create(repoRoot, name, "some-ref")` → branch at that ref, worktree checks it out.
- `TestCreate_WithDetachedRef` — `Create(repoRoot, name, "<sha>")` → branch at that SHA, worktree in detached state.

**`pkg/instance/instance_test.go`:**

- `TestUp_WithRef` — `SourceRef` set, branch created from that ref, record has `SourceRef`.
- `TestUp_WithoutRef` — `SourceRef` empty, behaviour unchanged, record has empty `SourceRef`.

### End-to-end test

`TestEndToEnd_UpWithRef` (`cmd/plax/e2e_test.go`) — uses a fixture repo
with a second branch:

- `plax up i1 --ref other-branch` succeeds.
- The worktree is at `other-branch`'s HEAD.
- Run the fixture command inside the worktree — it produces output matching
  `other-branch`'s version.
- `plax up i2` (no `--ref`) branches from the fixture repo's main HEAD.
- Both instances run concurrently on different ports.
- `plax down i1 && plax down i2` clean up both.

---

## Acceptance criteria

- [x] `plax up i1` (no `--ref`) behaves identically to before this plan
- [x] `plax up i1 --ref main` creates an instance branched from `main` (explicitly, same result as the default when on `main`)
- [x] `plax up i1 --ref other-branch` creates an instance branched from `other-branch`, and commands run inside the worktree see that branch's file contents
- [x] `plax up i1 --ref <sha>` creates a worktree at that commit; the worktree is in detached HEAD state and the instance is usable
- [x] `plax up i1 --ref pr/3861` and `plax up i1 --ref 3861` both resolve to `refs/pull/3861/head` via `git fetch` (originally only when absent; Plan 25 refreshes on every use)
- [x] `plax up i1 --ref nonexistent` fails with a clear error message before any side effects
- [x] `plax status i1` reports the source ref when one was used
- [x] `InstanceRecord.SourceRef` is populated with the user-supplied `--ref` value (not the resolved SHA)
- [x] `go vet ./...` passes
- [x] `go test -race -count=1 ./...` passes (both with and without `PLAX_TEST_POSTGRES_URL`)
- [x] `golangci-lint run` passes

---

## Dependencies

| Package | Import path | Version | Purpose |
|---|---|---|---|
| No new external dependencies. | | | |

All work uses existing project packages:

- `github.com/alecthomas/kong` — `--ref` flag on `UpCmd`
- `github.com/apollopower/plax/pkg/instance`
- `github.com/apollopower/plax/pkg/worktree`
- `github.com/apollopower/plax/pkg/registry`
- `github.com/apollopower/plax/pkg/blueprint`

Standard library additions:

- `context` — cancellation-aware `ResolveRef` fetch (Plan 25)
- `strconv` — PR number parsing in `ResolveRef`
- `os/exec` — `git fetch` in `ResolveRef`

No new external dependencies. `gh` CLI (GitHub CLI) is deliberately **not**
required — `git fetch origin refs/pull/<N>/head` works without it on any
Git remote that exposes pull request refs (GitHub, GitLab, Bitbucket, and
Gitea all do). The `gh` fallback from the original issue proposal is
unnecessary.

---

## Deferred items

| Item | Deferred to | Reason |
|---|---|---|
| `--from <sha>` separate flag | — | `--ref <sha>` covers this. A separate flag adds complexity without new capability. |
| `gh pr view` integration for PR title/description in registry | Later plan | Nice-to-have for `ls --json` output but not blocking. |
| `plax up` recording the PR description in the registry for display in `status` | When `status` grows a detail view | The `SourceRef` field is sufficient for provenance; richer metadata belongs in a future plan. |
| Automatic PR branch checkout in the worktree (instead of detached) | Later plan | Detached HEAD is the safest default — it prevents accidental pushes. A `--branch` mode that creates a tracking branch inside the worktree can be added later. |
| Interaction with plan 10 (status worktree HEAD) | Plan 10 | If plan 10 lands first, `codeDrift` already measures from the worktree's actual HEAD. `--ref` instances then naturally measure against the source ref's base, not the repo-root's base. If plan 10 is not merged, `--ref` instances will still report incorrect drift — but no worse than before, and the `SourceRef` field gives plan 10 the information it needs to fix it. |
