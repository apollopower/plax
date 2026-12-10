# Plan 25 — Refresh PR refs on every `plax up --ref`

## Objective

Make `plax up --ref <PR>` resolve to the PR's current head on every run,
print the resolved commit, and fall back to an existing local ref with an
explicit warning when the refresh fails (issue
[#95](https://github.com/apollopower/plax/issues/95)). This supersedes plan
12's "fetch only when the ref is absent" behavior.

**Out of scope:** pinning branch creation to the resolved SHA
([#99](https://github.com/apollopower/plax/issues/99)), sanitizing the
pre-existing fatal fetch error
([#100](https://github.com/apollopower/plax/issues/100)), and reordering
resolution after the name/branch collision checks
([#101](https://github.com/apollopower/plax/issues/101)). Those are tracked
separately. `down` teardown and `--parent` stacking are unchanged.

## Package layout

```text
pkg/worktree/
  worktree.go        # RefResolution; forced PR ref fetch, commit, warning
  worktree_test.go   # refetch, fallback, cancellation, tag, explicit-ref tests
pkg/instance/
  instance.go        # Deps.ResolvedCommit for the progress line
  up.go              # "from <source> @ <short sha>" progress line
cmd/plax/
  main.go            # consume RefResolution; print the non-fatal warning
  e2e_test.go        # configured E2E: PR head advances between two ups
cmd/plax/guide.md    # --ref always-current semantics
docs/
  manual.md                  # --ref semantics and resolution output
  plans/12-up-ref-flag.md    # mark the skip-if-present behavior superseded
  plans/index.md             # phase 25 inventory entry
```

The worktree package owns ref resolution and fetch policy. The CLI layer owns
user-facing warnings and progress output. No registry shape changes are
required.

## Type specifications

### `pkg/worktree`

```go
// RefResolution is the outcome of resolving a user-supplied --ref value.
type RefResolution struct {
    // Ref is a git ref or commit accepted by `git branch`. Empty means the
    // caller branches from the repo-root HEAD.
    Ref string

    // Commit is the full 40-hex commit the ref resolved to at resolution
    // time. Annotated tags are peeled to their commit. Non-empty whenever
    // Ref is non-empty; a ref that cannot be peeled to a commit is an
    // error. Branch creation still uses Ref, so a ref that moves before
    // checkout can differ (pinning is #99).
    Commit string

    // Warning is a non-fatal resolution warning, such as a PR ref served
    // from a stale local ref after a failed refresh. Empty when clean.
    Warning string
}

// ResolveRef resolves a user-supplied ref string. PR numbers always attempt
// a forced fetch of refs/pull/<N>/head; if that fetch fails for a non-
// cancellation reason and a local ref exists, the local resolution is
// returned with Warning set. A canceled context aborts without fallback.
func ResolveRef(ctx context.Context, repoRoot, ref string) (RefResolution, error)
```

`RefResolution` is internal API only; it has no JSON tags and is not
persisted. `Create(repoRoot, name, sourceRef)` keeps its current signature.

### `pkg/instance`

```go
type Deps struct {
    // ... existing fields ...

    // ResolvedCommit is the exact commit ResolvedRef pointed to at
    // resolution time. Displayed in the up summary; empty when no --ref
    // was used.
    ResolvedCommit string
}
```

No registry field changes. `SourceRef` remains the user-supplied `--ref`
value, while `BaseRef`/`BaseCommit` keep their existing provenance meaning.
Branch creation keeps using `Deps.ResolvedRef`; pinning it to
`ResolvedCommit` is [#99](https://github.com/apollopower/plax/issues/99).

## Algorithms

### Ref resolution

```text
ResolveRef(ctx, repoRoot, ref) -> (RefResolution, error)

1. ref == "" → {"", "", ""}, nil.
2. Classify the input:
   a. bare integer or "pr/<integer>" → PR number N.
   b. explicit "refs/pull/<integer>/head" → also PR number N. A pull head is
      mutable, so an explicit form gets the same refresh as a bare number.
   c. "pr/<non-integer>" → error, unchanged wording. Any other `refs/...`
      value, including `refs/pull/7/merge` or a malformed pull ref, is not
      a PR head and follows the explicit ref path.
   d. anything else → non-PR path below.
3. PR path:
   a. fetchRef := "refs/pull/" + N + "/head".
   b. Run with exec.CommandContext:
        git fetch origin +refs/pull/N/head:refs/pull/N/head
      ⚠ The leading "+" is required. A force-pushed PR head must replace
        the local ref; a plain fetch refuses a non-fast-forward update.
      ⚠ Cancellation is not an offline fallback. If ctx is done, return the
        context error and do not touch the local ref. runUp derives this
        context from SIGINT/SIGTERM, so falling back would continue an `up`
        the user aborted.
   c. Fetch succeeded: peel fetchRef to a full commit and return
      {Ref: fetchRef, Commit: commit, Warning: ""}.
   d. Fetch failed for a non-cancellation reason and RefExists(fetchRef):
      peel the local ref and return
      {Ref: fetchRef, Commit: localCommit,
       Warning: "could not refresh PR #N from origin; using local
                 refs/pull/N/head at <short sha>"}.
      ⚠ The warning is a fixed, sanitized sentence. Do not include git's
        fetch output, which can contain the remote URL or credentials.
   e. Fetch failed and no local ref: return the existing "cannot fetch
      PR #N" error. It still includes git output today; sanitizing that
      pre-existing path is [#100](https://github.com/apollopower/plax/issues/100).
4. Explicit "refs/..." that is not exactly `refs/pull/<digits>/head`:
   verify as today, then peel the selected ref to a full commit. This is
   local-only: `refs/pull/7/merge` and malformed pull refs keep their
   existing verified-as-is behavior and are not refreshed.
5. Branch, tag, or commit SHA: use the existing local-then-origin/ rule,
   then peel the selected ref to a full commit.
   ⚠ Peel with `<ref>^{commit}`. Plain `git rev-parse <tag>` returns the
     annotated tag object's SHA, not the commit `git branch` checks out.
   ⚠ A revision that resolves to an object but not a commit (for example a
     tag pointing at a tree) is a `ResolveRef` error before any side effect.
     Do not defer that failure to `git branch`.
```

⚠ A failed refresh must never silently reuse the local ref. The warning is
the contract that lets the caller see which commit it booted.

⚠ If the fetch succeeds but the fetched ref cannot be resolved (corrupt or
racing ref update), return an error rather than falling back to the previous
local value.

⚠ Do not delete `refs/pull/*` on `down`. Cleanup is unnecessary once every
`up` refreshes, and deleting a ref would make an offline retry impossible.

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
     "creating branch and worktree from <SourceRef> @ <short ResolvedCommit>..."
 else:
     "creating branch and worktree..."   // unchanged, including --parent
```

The short form is the first seven hex characters. The summary remains on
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
"behind". That is the existing drift semantic, not a new status change here.

## CLI specification

```text
plax up [--ref <ref>] <name>
```

- `--ref 42`, `--ref pr/42`, and `--ref refs/pull/42/head` always refresh the
  PR ref from `origin` before creating the branch.
- A successful refresh and a clean local resolution print the progress line
  with the short commit:
  `creating branch and worktree from 42 @ 6a89294...`
- A failed refresh with a local ref prints the warning and proceeds. `up`
  still exits 0 if the rest of provisioning succeeds.
- A failed refresh without a local ref exits 1 before any side effect.
- SIGINT/SIGTERM during the fetch returns the context error; it never falls
  back.
- Branch, tag, SHA, and `--parent` behavior is otherwise unchanged.
- No new flags, stdout records, or JSON output. Existing exit-code rules hold.

## Error handling

| Failure mode | Expected behavior |
|---|---|
| PR ref fetch fails, local ref exists | Fixed warning with local SHA → proceed; no fetch output, no credential leak |
| PR ref fetch fails, no local ref | Existing "cannot fetch PR #N" error → exit 1 before side effects ([#100](https://github.com/apollopower/plax/issues/100) tracks sanitizing it) |
| `origin` remote missing | Same fallback/error split as any fetch failure |
| PR number is not an integer | Existing `--ref` parse error → exit 1 |
| Explicit `refs/pull/N/merge` or malformed pull ref | Treated as an explicit ref → verified locally, never refreshed |
| Fetch succeeds, ref is not resolvable | Error → exit 1; never reuse the pre-fetch value |
| PR force-pushed (non-fast-forward) | Forced fetch updates the local ref → new head is used |
| Annotated tag input | Peeled to its commit for display; checkout still uses the ref until [#99](https://github.com/apollopower/plax/issues/99) |
| Revision is not a commit (tag at a tree) | `ResolveRef` error → exit 1 before branch creation |
| Explicit non-pull `refs/...` | Verified and peeled locally as today → no network access |
| Local ref is current | Fetch updates it in place → same SHA, no warning |
| User is offline with a local ref | Warning plus the SHA used → provisioning continues |
| SIGINT/SIGTERM during the fetch | Return the context error → no fallback, no side effects |
| Offline with no local ref | Error → no branch, worktree, or registry record created |
| Instance/branch collision | Existing check in `instance.Up` after resolution → may have fetched ([#101](https://github.com/apollopower/plax/issues/101)) |

## Tests

### Unit tests (`pkg/worktree/worktree_test.go`)

- `TestWorktree_ResolveRefPRRefetchesExistingLocalRef` — a bare origin gains
  a new commit on `refs/pull/7/head`; a second `ResolveRef` returns the new
  SHA, proving presence alone no longer short-circuits the fetch.
- `TestWorktree_ResolveRefPRFetchFailureFallsBackToLocal` — local ref exists,
  origin is unreachable; returns the local SHA, a non-empty warning naming
  it, and no error.
- `TestWorktree_ResolveRefPRFetchFailureWithoutLocal` — unreachable origin,
  no local ref; returns an error and no resolution.
- `TestWorktree_ResolveRefPRFetchCancellationNoFallback` — cancel the context
  during the fetch; the call returns the context error and does not reuse a
  local pull ref.
- `TestWorktree_ResolveRefExplicitPullRefRefetches` — `refs/pull/7/head`
  input follows the PR refresh path.
- `TestWorktree_ResolveRefExplicitPullMergeNotRefreshed` —
  `refs/pull/7/merge` is verified locally as an explicit ref, not refreshed.
- `TestWorktree_ResolveRefExplicitNonPullRefNotFetched` — `refs/heads/main`
  is verified locally, not fetched.
- `TestWorktree_ResolveRefReturnsCommitForBranchTagSHA` — branch, annotated
  tag, and full/abbreviated SHA inputs all populate `Commit` with a 40-hex
  commit; the annotated tag is peeled, not returned as a tag-object SHA.
- `TestWorktree_ResolveRefNonCommitRevisionFails` — a tag pointing at a tree
  fails in `ResolveRef`; no partial resolution reaches `git branch`.
- `TestWorktree_ResolveRefEmptyHasNoCommit` — the empty ref returns the zero
  resolution.
- Update the existing `ResolveRef` tests to pass a context and assert `Ref`
  and `Commit` on the new result type. The PR fixtures must gain a bare
  `origin`; a local-only fixture would exercise the offline-fallback path
  instead of the fetch. Keep a separate no-`origin` fixture for the fallback
  assertions.

### End-to-end tests (`cmd/plax/e2e_test.go`, Postgres-gated)

- `TestEndToEnd_UpWithRefRefreshesPRHead` — seed a bare origin with
  `refs/pull/7/head`; `up --ref 7`; capture the worktree HEAD and the stderr
  line; advance the remote PR ref; `down` then `up --ref 7`; assert the
  second worktree is at the new head and the stderr line shows it.
- `TestEndToEnd_UpWithRefOfflineFallsBack` — with a local PR ref present and
  `origin` pointed at a missing path, `up --ref 7` succeeds, stderr contains
  the fallback warning and the local short SHA, and the worktree is at that
  commit.

## Acceptance criteria

- [ ] After a new push to PR N, `plax up b --ref N` checks out the PR's
      current head even when `refs/pull/N/head` already exists locally.
- [ ] `plax up --ref N` prints the resolved commit SHA in its progress line.
- [ ] With a local ref and an unreachable `origin`, `up --ref N` proceeds and
      warns with the SHA it used.
- [ ] With no local ref and an unreachable `origin`, `up --ref N` fails
      before any side effect.
- [ ] SIGINT/SIGTERM during the PR fetch aborts with the context error; it
      never falls back to a stale local ref.
- [ ] Explicit `refs/pull/N/head` refreshes; other explicit `refs/...`
      inputs remain local-only.
- [ ] Branch, tag, SHA, and `--parent` resolution are unchanged; annotated
      tags report their commit SHA.
- [ ] A revision that cannot be peeled to a commit (such as a tag pointing
      at a tree) fails in `ResolveRef` before any side effect.
- [ ] The offline fallback warning is a fixed sentence with a short SHA and
      never includes git fetch output or a remote URL.
- [ ] Unit tests pass with the race detector; the configured E2E scenario
      passes; `gofmt`, `go vet`, `golangci-lint`, and `make check` pass.
- [ ] Guide, manual, plan 12, and the plan index describe the new behavior.

## Dependencies

No new external modules.

- Standard library: `context` (cancellation-aware fetch), `os/exec`
  (fetch and rev-parse), `strconv` (PR parsing, already imported), `strings`
  (prefix/trim handling), and `regexp` if the explicit pull-ref matcher is
  implemented as a pattern.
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
