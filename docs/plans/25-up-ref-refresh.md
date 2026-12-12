# Plan 25 — Refresh PR refs on every `plax up --ref`

## Objective

Make `plax up --ref <PR>` resolve to the PR's current head on every run,
print the resolved commit, and fall back to an existing local ref with an
explicit warning when the refresh fails (issue
[#95](https://github.com/apollopower/plax/issues/95)). This supersedes plan
12's "fetch only when the ref is absent" behavior.

**Out of scope:** branch, tag, SHA, and explicit `refs/...` handling are
unchanged. Only bare PR numbers and `pr/N` refresh and print a commit.
Pinning branch creation to that SHA is
[#99](https://github.com/apollopower/plax/issues/99); sanitizing the
pre-existing fatal fetch error is
[#100](https://github.com/apollopower/plax/issues/100); reordering
resolution after collision checks is
[#101](https://github.com/apollopower/plax/issues/101). `down` and `--parent`
are unchanged.

## Package layout

```text
pkg/worktree/
  worktree.go        # RefResolution; forced PR ref fetch and fallback warning
  worktree_test.go   # refetch, force-push, timeout, fallback, cancellation, non-PR tests
pkg/instance/
  instance.go        # Deps.ResolvedCommit for the progress line
  up.go              # "from <source> @ <short sha>" for PR refs
cmd/plax/
  main.go            # consume RefResolution; print the non-fatal warning
  e2e_test.go        # configured E2E: PR head advances between two ups
cmd/plax/guide.md    # --ref always-current semantics for PR numbers
docs/
  manual.md                  # --ref semantics and resolution output
  plans/12-up-ref-flag.md    # mark the skip-if-present behavior superseded
  plans/index.md             # phase 25 inventory entry
```

The worktree package owns PR ref resolution and fetch policy. The CLI layer
owns warnings and progress output. No registry shape changes are required.

## Type specifications

### `pkg/worktree`

```go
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

// ResolveRef switches to the forced-fetch path only for bare integers and
// pr/<N>. Every other input keeps the existing validation behavior and
// returns {Ref: input, Commit: "", Warning: ""}. A canceled context aborts
// without fallback.
func ResolveRef(ctx context.Context, repoRoot, ref string) (RefResolution, error)

// fetchTimeout bounds one PR ref fetch. A package variable so tests can
// shrink it; it is not user-configurable. Tests that change it restore the
// previous value and do not run in parallel.
var fetchTimeout = 30 * time.Second
```

`RefResolution` is internal API only; it has no JSON tags and is not
persisted. `Create(repoRoot, name, sourceRef)` keeps its current signature.

### `pkg/instance`

```go
type Deps struct {
    // ... existing fields ...

    // ResolvedCommit is the commit a PR ref resolved to, for the progress
    // line. Empty when no --ref was used or the ref was not a PR ref.
    ResolvedCommit string
}
```

No registry field changes. `SourceRef` remains the user-supplied `--ref`
value; `BaseRef`/`BaseCommit` keep their existing provenance meaning.
Branch creation keeps using `Deps.ResolvedRef`; pinning it to
`ResolvedCommit` is [#99](https://github.com/apollopower/plax/issues/99).

## Algorithms

### PR ref resolution

```text
ResolveRef(ctx, repoRoot, ref) -> (RefResolution, error)

1. ref == "" → {"", "", ""}, nil.
2. Classify:
   a. bare integer → PR number N, go to 3.
   b. "pr/" prefix → require the remainder to be an integer. A non-integer
      remainder keeps the existing "--ref ... expecting a PR number" error;
      it must not fall through to branch resolution. Then go to 3.
   c. otherwise → keep the existing code path exactly (explicit refs/,
      branch, tag, or SHA) and return
      {Ref: selected, Commit: "", Warning: ""}.
   ⚠ Do not fetch, peel, or print anything for non-PR inputs.
3. fetchRef := "refs/pull/" + N + "/head".
   a. fctx, cancel := context.WithTimeout(ctx, fetchTimeout); defer cancel()
      cmd := exec.CommandContext(fctx, "git", "fetch", "origin",
                                "+refs/pull/N/head:refs/pull/N/head")
      cmd.Dir = repoRoot
      cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
      ⚠ The timeout is a fetch failure, not a cancellation: with a local
        ref, warn and fall back; without one, return the fetch error.
      ⚠ After the fetch returns, check the parent ctx: if ctx.Err() != nil,
        return that error and do not touch the local ref. runUp derives it
        from SIGINT/SIGTERM, so falling back would continue an `up` the user
        aborted. A timeout in fctx with a live parent is a fetch failure and
        does fall back.
      ⚠ GIT_TERMINAL_PROMPT=0 prevents an interactive credential prompt from
        blocking a non-interactive `up`; credential helpers still work.
      ⚠ The leading "+" is required. A force-pushed PR head must replace
        the local ref; a plain fetch refuses a non-fast-forward update.
   b. Fetch succeeded: resolve fetchRef to a full commit with the
      context-aware rev-parse described below. After it returns, re-check
      ctx.Err() and return that error instead of a resolution if it is set.
      Otherwise return {Ref: fetchRef, Commit: commit, Warning: ""}.
   c. Fetch failed for a non-cancellation reason and RefExists(fetchRef):
      resolve the local ref with the same context-aware rev-parse, re-check
      ctx.Err(), then return
      {Ref: fetchRef, Commit: localCommit,
       Warning: "could not refresh PR #N from origin; using local
                 refs/pull/N/head at <short sha>"}.
      ⚠ The warning is a fixed, sanitized sentence. Do not include git's
        fetch output, which can contain the remote URL or credentials.
   d. Fetch failed and no local ref: return the existing "cannot fetch
      PR #N" error. It still includes git output today; sanitizing that
      pre-existing path is [#100](https://github.com/apollopower/plax/issues/100).
```

⚠ A failed refresh must never silently reuse the local ref. The warning is
the contract that lets the caller see which commit it booted.

⚠ If the fetch succeeds but the ref cannot be resolved (corrupt or racing
update), return an error rather than falling back to the previous local
value.

⚠ Every `rev-parse` runs under the parent context:

```go
cmd := exec.CommandContext(ctx, "git", "rev-parse", ref)
cmd.Dir = repoRoot
```

Pass the computed `ref` variable, not a quoted literal, and set the
directory explicitly. The post-fetch check alone is not enough: a signal can
land between that check and the commit read. Check `ctx.Err()` before
interpreting the result and return the context error instead of a resolution.

⚠ Do not delete `refs/pull/*` on `down`. Cleanup is unnecessary once every
PR `up` refreshes, and deleting a ref would make an offline retry
impossible.

### Up wiring

```text
runUp:
 1. res, err := worktree.ResolveRef(ctx, root, cmd.Ref)
    ⚠ ctx is the signal-aware context already created by runUp.
 2. err != nil → return before buildDeps or any side effect. A canceled
    context returns here; it never falls back to a stale local ref.
 3. res.Warning != "" → print "warning: <Warning>" to stderr.
 4. deps.ResolvedRef = res.Ref
    deps.ResolvedCommit = res.Commit
 5. Continue with the existing up lifecycle.

up.go progress line:
 if Deps.SourceRef != "":
     if Deps.ResolvedCommit != "":
         "creating branch and worktree from <SourceRef> @ <short ResolvedCommit>..."
     else:
         "creating branch and worktree from <SourceRef>..."   // non-PR, existing
 else:
     "creating branch and worktree..."   // no --ref, including --parent
```

The short form is the first seven hex characters. The summary stays on
stderr; the full commit stays available through `git rev-parse HEAD` in the
worktree and through the registry's `BaseCommit`. `BaseRef` still records the
resolved ref.

⚠ `runUp` resolves the ref before `instance.Up` checks whether the instance
or branch already exists. With a forced fetch, a collision failure can still
refresh `refs/pull/N/head`. Reordering that is
[#101](https://github.com/apollopower/plax/issues/101), not part of this
plan.

⚠ `status` keeps using `BaseRef` for code drift. For a PR instance that is
the live pull head, so refreshing it can make an existing instance report
"behind". That is the existing drift semantic, not a new status change.

## CLI specification

```text
plax up [--ref <ref>] <name>
```

- `--ref 42` and `--ref pr/42` always refresh the PR ref from `origin` and
  print the progress line with the short commit:
  `creating branch and worktree from 42 @ 6a89294...`
- A failed refresh with a local PR ref prints the warning and proceeds. `up`
  still exits 0 if the rest of provisioning succeeds.
- A failed refresh without a local PR ref exits 1 before any side effect.
- SIGINT/SIGTERM during the fetch or a `rev-parse` returns the context
  error; it never falls back and never returns a resolution. A fetch that
  stalls past the internal timeout is a normal fetch failure and follows the
  fallback/error split.
- Branch, tag, SHA, explicit `refs/...`, and `--parent` behavior is
  unchanged; those inputs print no commit suffix.
- No new flags, stdout records, or JSON output. Existing exit-code rules hold.

## Error handling

| Failure mode | Expected behavior |
|---|---|
| PR ref fetch fails, local ref exists | Fixed warning with local SHA → proceed; no fetch output, no credential leak |
| PR ref fetch fails, no local ref | Existing "cannot fetch PR #N" error → exit 1 before side effects ([#100](https://github.com/apollopower/plax/issues/100) tracks sanitizing it) |
| `origin` remote missing for a PR ref | Same fallback/error split as any fetch failure |
| PR number is not an integer | Existing `--ref` parse error → exit 1 |
| Fetch succeeds, ref is not resolvable | Error → exit 1; never reuse the pre-fetch value |
| PR force-pushed (non-fast-forward) | Forced fetch updates the local ref → new head is used |
| Local PR ref is current | Fetch updates it in place → same SHA, no warning |
| User is offline with a local PR ref | Warning plus the SHA used → provisioning continues |
| PR fetch times out | Treat as a non-cancellation failure → local fallback or error |
| SIGINT/SIGTERM during the fetch | Return the context error → no fallback, no side effects |
| SIGINT/SIGTERM during or after `rev-parse` | Return the context error → no resolution, no fallback, no branch |
| Offline with no local PR ref | Error → no branch, worktree, or registry record created |
| Non-PR ref (`main`, tag, SHA, `refs/...`) | Existing behavior unchanged → no fetch, no commit suffix |
| Instance/branch collision | Existing check in `instance.Up` after resolution → may have fetched ([#101](https://github.com/apollopower/plax/issues/101)) |

## Tests

### Unit tests (`pkg/worktree/worktree_test.go`)

- `TestWorktree_ResolveRefPRRefetchesExistingLocalRef` — a bare origin gains
  a new commit on `refs/pull/7/head`; a second `ResolveRef` returns the new
  SHA, proving presence alone no longer short-circuits the fetch.
- `TestWorktree_ResolveRefPRForcePushReplacesLocalRef` — rewind the remote
  PR ref to a different commit (non-fast-forward); a second `ResolveRef`
  replaces the local ref and returns the rewritten SHA. This is the test that
  fails without the leading `+` in the refspec.
- `TestWorktree_ResolveRefPRFetchFailureFallsBackToLocal` — local ref exists,
  origin is unreachable; returns the local SHA, a non-empty warning naming
  it, and no error.
- `TestWorktree_ResolveRefPRFallbackWarningSanitized` — the fake `git` prints
  a remote URL and a secret to stderr and fails the fetch; the warning
  contains neither, only the fixed sentence and the short SHA.
- `TestWorktree_ResolveRefPRFetchFailureWithoutLocal` — unreachable origin,
  no local ref; returns an error and no resolution.
- `TestWorktree_ResolveRefPRFetchSucceedsRefUnresolvable` — the fake `git`
  lets `fetch` succeed but fails the following `rev-parse`; returns an error
  and never reuses the pre-fetch value.
- `TestWorktree_ResolveRefPRPrefixNonInteger` — `pr/abc` returns the
  existing PR-number error; it must not fall through to branch resolution.
- `TestWorktree_ResolveRefPRFetchCancellationNoFallback` — cancel the context
  during the fetch; the call returns the context error and does not reuse a
  local pull ref.
- `TestWorktree_ResolveRefPRCancellationAfterFetch` — let the fetch succeed,
  then cancel while a fake `git` blocks on `rev-parse`; returns the context
  error and an empty `RefResolution`. A `pkg/worktree` test cannot observe
  branch creation; the empty resolution is the boundary that makes `runUp`
  stop before `instance.Up`.
- `TestWorktree_ResolveRefPRFetchTimeoutFallsBack` — shrink `fetchTimeout`
  and use a fake `git` wrapper that stalls only on `fetch`, delegating other
  subcommands to the real binary; with a local ref, return its SHA and a
  warning.
- `TestWorktree_ResolveRefPRFetchTimeoutWithoutLocal` — same stalled fetch
  with no local ref → error.
- `TestWorktree_ResolveRefNonPRUnchanged` — branch, tag, SHA, and explicit
  `refs/...` inputs return `Commit == ""` and `Warning == ""`.
- `TestWorktree_ResolveRefNonPRNoFetch` — with `origin` pointed at a missing
  path and a fake `git` recorder, the same non-PR inputs succeed with zero
  `fetch` calls. Add a tag fixture; the current tests have no tag case.
- Update the existing PR tests to pass a context and assert `Ref` and
  `Commit`. The PR fixtures must gain a bare `origin`; a local-only fixture
  would exercise the offline-fallback path instead of the fetch.

### Lifecycle tests (`pkg/instance/up_test.go`)

- `TestInstance_Up_NonPRRefKeepsProgressLine` — `SourceRef` and `ResolvedRef`
  set with `ResolvedCommit == ""` (a branch/tag/SHA ref) still prints
  `creating branch and worktree from <ref>...`, with no `@` suffix.
- `TestInstance_Up_PRRefProgressLine` — `SourceRef = "7"`,
  `ResolvedRef = "refs/pull/7/head"`, and `ResolvedCommit` set; stderr
  contains `creating branch and worktree from 7 @ <first 7 hex>...` as its
  own line.

### End-to-end tests (`cmd/plax/e2e_test.go`, Postgres-gated)

- `TestEndToEnd_UpWithRefRefreshesPRHead` — seed a bare origin with
  `refs/pull/7/head`; `up --ref 7`; capture the worktree HEAD and the stderr
  line; advance the remote PR ref; `down` then `up --ref 7`; assert the
  second worktree is at the new head and the stderr line shows the
  seven-character short SHA.
- `TestEndToEnd_UpWithRefForcePush` — after the first `up`, rewrite the
  remote PR ref to a different commit (non-fast-forward); `down` then
  `up --ref 7`; assert the worktree follows the rewritten head. Keep this
  separate from the fast-forward case so a missing `+` is unmistakable.
- `TestEndToEnd_UpWithRefOfflineFallsBack` — with a local PR ref present and
  `origin` pointed at a missing path, `up --ref 7` succeeds, stderr contains
  the fallback warning and the local short SHA, and the worktree is at that
  commit. Assert the warning does not include the missing path.
- `TestEndToEnd_UpWithRefNoLocalFailsBeforeSideEffects` — delete the local
  PR ref and point `origin` at a missing path; `up --ref 7` fails, and no
  branch, worktree, or registry entry is created.
- Extend `TestEndToEnd_UpWithRef` to assert the `other-branch` case prints
  `creating branch and worktree from other-branch...` with no `@` suffix.

## Acceptance criteria

- [x] After a new push to PR N, `plax up b --ref N` checks out the PR's
      current head even when `refs/pull/N/head` already exists locally.
- [x] After a force-push to PR N, `plax up b --ref N` replaces the local ref
      and checks out the rewritten head.
- [x] `plax up --ref N` and `plax up --ref pr/N` print
      `creating branch and worktree from <ref> @ <7-hex>...`.
- [x] With a local ref and an unreachable `origin`, `up --ref N` proceeds and
      warns with the SHA it used; the warning contains no remote URL or fetch
      output.
- [x] With no local ref and an unreachable `origin`, `up --ref N` fails
      before any side effect: no branch, no worktree, no registry record.
- [x] `pr/<non-integer>` fails with the PR-number error and does not fall
      through to branch resolution.
- [x] SIGINT/SIGTERM during the PR fetch aborts with the context error; it
      never falls back to a stale local ref. Cancellation after a successful
      fetch but before a resolution returns the context error and an empty
      resolution, so `runUp` never reaches branch creation.
- [x] A stalled PR fetch times out (~30s) and follows the same fallback/error
      split as any other fetch failure.
- [x] Branch, tag, SHA, and explicit `refs/...` resolution perform no fetch,
      are unchanged, and print no commit suffix. `--parent` is unchanged.
- [x] Unit tests pass with the race detector; the configured E2E scenarios
      pass; `gofmt`, `go vet`, `golangci-lint`, and `make check` pass.
- [x] Guide, manual, plan 12, and the plan index describe the new behavior.

## Dependencies

No new external modules.

- Standard library: `context` (cancellation-aware, bounded fetch), `os`
  (environment for the prompt guard), `os/exec` (fetch and rev-parse),
  `strconv` (PR parsing, already imported), `strings` (the `pr/` prefix), and
  `time` (the fetch timeout).
- Existing internal packages: `pkg/worktree`, `pkg/instance`, and the
  existing `github.com/alecthomas/kong` CLI structs.
- No `gh` dependency: `git fetch origin +refs/pull/N/head:...` works with
  any remote that exposes pull refs, and the fallback covers no-network use.

## Split-out follow-ups

| Issue | Why it is not in this plan |
|---|---|
| [#99](https://github.com/apollopower/plax/issues/99) pin `--ref` creation to the resolved commit | Race hardening beyond the issue's acceptance |
| [#100](https://github.com/apollopower/plax/issues/100) sanitize fatal fetch errors | Pre-existing credential leak in the error path |
| [#101](https://github.com/apollopower/plax/issues/101) check names before fetching | New ordering/preflight behavior caused by the forced fetch |
