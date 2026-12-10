# Plan 25 — Refresh PR refs on every `plax up --ref`

## Objective

Make `plax up --ref <PR>` resolve to the PR's current head on every run,
print the resolved commit, and fall back to an existing local ref with an
explicit warning when the refresh fails (issue
[#95](https://github.com/apollopower/plax/issues/95)). This supersedes plan
12's "fetch only when the ref is absent" behavior.

**Out of scope:** no new command. Branch, tag, and SHA resolution,
`--parent` stacking, the `up` lifecycle, and `down` teardown are unchanged.
The local `refs/pull/<N>/head` ref is intentionally left in place: every
future `up` refreshes it.

## Package layout

```text
pkg/worktree/
  worktree.go        # RefResolution result; forced PR ref fetch and offline fallback
  worktree_test.go   # refetch, fallback, explicit-pull-ref, and commit tests
pkg/instance/
  instance.go        # Deps.ResolvedCommit for branch creation and the summary
  up.go              # "from <source> @ <short sha>" progress line
pkg/status/
  status_test.go     # documents that PR code drift tracks the live pull head
cmd/plax/
  main.go            # consume RefResolution; print the non-fatal warning
  main_test.go       # preflight: collision rejects before any PR fetch
  e2e_test.go        # configured E2E: PR head advances between two ups
cmd/plax/guide.md    # --ref always-current semantics
docs/
  manual.md                    # --ref semantics and resolution output
  design.md                    # code drift: recorded base, including a PR head
  plans/12-up-ref-flag.md      # mark the skip-if-present behavior superseded
  plans/index.md               # phase 25 inventory entry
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

    // Commit is the full 40-hex commit git branch will check out. Annotated
    // tags are peeled to their commit. Non-empty whenever Ref is non-empty;
    // a ref that cannot be peeled to a commit is an error, not a partial
    // resolution.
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
    // resolution time. It is both displayed in the up summary and passed
    // to branch creation, so the printed SHA is the checked-out commit even
    // if the ref moves in between. Empty when no --ref was used.
    ResolvedCommit string
}
```

No registry field changes. `SourceRef` remains the user-supplied `--ref`
value, while `BaseRef`/`BaseCommit` keep their existing provenance meaning.

## Algorithms

### Preflight before resolution

`runUp` currently resolves the ref before `instance.Up` checks whether the
instance or branch already exists. With a forced fetch, a failed command
would still mutate the shared `refs/pull/N/head`, and `status` uses that ref
as `BaseRef`; another PR instance's code dimension could flip because of a
collision failure.

```
runUp preflight (before ResolveRef):
 1. Open the registry read-only and reject an existing instance with the
    same "instance %q already exists" error.
 2. Reject an existing plax/<name> branch with the same cleanup hint as up.
 3. Close the registry, then resolve the ref.
```

Keep the existing checks in `instance.Up` as defense in depth. The preflight
is deliberately duplicated: it must run before any network side effect, and
it must not hold the registry lock across `buildDeps`.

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
   d. Fetch failed and RefExists(fetchRef): peel the local ref and return
      {Ref: fetchRef, Commit: localCommit,
       Warning: "could not refresh PR #N from origin; using local
                 refs/pull/N/head at <short sha>"}.
      ⚠ Do not interpolate git's fetch output here: it can contain the
        remote URL or embedded credentials. The warning is a fixed,
        sanitized sentence; the fatal fetch error in step e uses the same
        sanitized style.
   e. Fetch failed and no local ref: return "cannot fetch PR #N — check that
      'origin' is configured and reachable and that a PR with that number
      exists" with no git output appended. The message keeps a fixed,
      sanitized diagnostic hint; interpolated fetch output is removed
      because it can contain the remote URL or embedded credentials.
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

⚠ The fallback warning is a fixed sentence with a short SHA, never git's
fetch output: remote diagnostics can carry a URL with credentials.

### Up wiring

```text
runUp:
 0. Preflight instance/branch existence; reject before any fetch.
 1. res, err := worktree.ResolveRef(ctx, root, cmd.Ref)
    ⚠ ctx is the signal-aware context already created by runUp.
 2. err != nil → return before buildDeps or any side effect. A canceled
    context returns here; it never falls back to a stale local ref.
 3. res.Warning != "" → print "warning: <Warning>" to stderr.
 4. deps.ResolvedRef = res.Ref
    deps.ResolvedCommit = res.Commit
 5. Continue with the existing up lifecycle.

up.go branch creation:
 if Deps.SourceRef != "" && Deps.ResolvedCommit != "":
     worktree.CreateFromCommit(repoRoot, name, Deps.ResolvedCommit)
 else:
     existing path (ResolvedRef, or repo-root HEAD; --parent unchanged)
 ⚠ Use the existing CreateFromCommit helper, not Create with a SHA: it
   enforces the full-40-hex invariant and matches the stacked-child path.
   Creating from the resolved commit, not the named ref, closes the window
   where the ref moves between resolution and checkout. The printed SHA and
   the booted commit are then identical.

up.go progress line:
 if Deps.SourceRef != "":
     "creating branch and worktree from <SourceRef> @ <short ResolvedCommit>..."
 else:
     "creating branch and worktree..."   // unchanged, including --parent
```

The short form is the first seven hex characters. A non-empty `Ref` always
has a non-empty `Commit`; a resolution that cannot produce a commit is an
error, so there is no partial-SHA fallback. The summary remains on stderr;
the full commit stays available through `git rev-parse HEAD` in the worktree
and through the registry's `BaseCommit`. `BaseRef` still records the
resolved ref, not the SHA.

### Status and the shared PR ref

`status.resolveBase` prefers `BaseRef` whenever it resolves. For a PR
instance that ref is `refs/pull/N/head`, which is mutable and is refreshed
by any `up --ref N`, including another instance's `up`. An existing
instance's code dimension can therefore start reporting "behind" when the
PR advances, even if this instance did nothing.

Keep that behavior: the code dimension answers "is this instance behind its
base?", and the base for a PR instance is the PR's current head. Pinning it
to `BaseCommit` would hide exactly the staleness issue #95 is about.

Do document it. `BaseCommit` still records the exact commit the instance
booted from; `BaseRef` is the live PR head used for drift. Add a status test
showing that refreshing the pull ref reports code drift while `BaseCommit`
retains the start commit, and update `docs/design.md`'s "instance branch
against main" wording to the recorded base (main, a branch, or a PR head).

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
- Branch, tag, SHA, and `--parent` resolution are unchanged; every `--ref`
  creation pins the resolved commit, so the printed SHA is what boots.
- No new flags, stdout records, or JSON output. Existing exit-code rules hold.

## Error handling

| Failure mode | Expected behavior |
|---|---|
| PR ref fetch fails, local ref exists | Fixed warning with local SHA → proceed; no fetch output, no credential leak, no silent stale boot |
| PR ref fetch fails, no local ref | "cannot fetch PR #N — check that 'origin' is configured and reachable and that a PR with that number exists" with no git output → exit 1; no credential leak |
| `origin` remote missing | Same fallback/error split as any fetch failure |
| PR number is not an integer | Existing `--ref` parse error → exit 1 |
| Instance or branch already exists | Preflight before `ResolveRef` → error without fetching or mutating `refs/pull/N/head` |
| Explicit `refs/pull/N/merge` or malformed pull ref | Treated as an explicit ref → verified locally, never refreshed |
| Fetch succeeds, ref is not resolvable | Error → exit 1; never reuse the pre-fetch value |
| Revision is not a commit (tag at a tree) | `ResolveRef` error → exit 1 before branch creation |
| PR ref is refreshed by another instance | `status` code drift tracks the refreshed pull head → reports behind; `BaseCommit` keeps the booted SHA |
| PR force-pushed (non-fast-forward) | Forced fetch updates the local ref → new head is used |
| Annotated tag input | Peeled to its commit for display and creation → the shown SHA matches the checkout |
| Ref moves between resolve and create | `CreateFromCommit` pins the resolved SHA → printed SHA and booted commit still match |
| Explicit non-pull `refs/...` | Verified and peeled locally as today → no network access |
| Local ref is current | Fetch updates it in place → same SHA, no warning |
| User is offline with a local ref | Warning plus the SHA used → provisioning continues |
| SIGINT/SIGTERM during the fetch | Return the context error → no fallback, no side effects |
| Offline with no local ref | Error → no branch, worktree, or registry record created |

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
- `TestWorktree_ResolveRefPRFetchErrorHidesCredentials` — an origin URL with
  embedded credentials produces the fixed "cannot fetch PR #N" error; the
  token/URL never appears in the message.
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
- `TestWorktree_CreateFromCommitPinsResolvedSHA` — with a ref that still
  moves, creating through `CreateFromCommit` checks out exactly that commit,
  so the displayed SHA equals the worktree HEAD; a non-40-hex value is
  rejected like the stacked-child path.
- Update the existing `ResolveRef` tests to assert `Ref` and `Commit` on the
  new result type. The PR fixtures must gain a bare `origin`; a local-only
  fixture would now exercise the offline-fallback path instead of the fetch.
  Keep a separate no-`origin` fixture for the fallback assertions.

### Status test (`pkg/status/status_test.go`)

- `TestStatus_CodeDrift_PRRefAdvanceReportsBehind` — a record with
  `BaseRef: refs/pull/7/head`, `BaseCommit: <old head>`, and a moved local
  pull ref reports code drift against the refreshed ref; `BaseCommit` keeps
  the booted SHA. This documents that PR starts intentionally track the live
  PR head.

### CLI / end-to-end tests

- `TestUp_PreflightRejectsExistingInstance` (`cmd/plax/main_test.go`) — an
  existing instance name fails before `ResolveRef`; a remote whose fetch
  would be observable records no fetch.
- `TestUp_PreflightRejectsExistingBranch` — a stranded `plax/<name>` branch
  fails with the existing cleanup hint before any fetch.
- `TestInstance_Up_WithResolvedCommitPinsBranch` (`pkg/instance`) — set
  `Deps.SourceRef` and `Deps.ResolvedCommit`, with `Deps.ResolvedRef` pointing
  at a ref that then moves; after `Up`, the worktree HEAD equals
  `ResolvedCommit`, proving the wiring selects `CreateFromCommit` rather than
  the named ref.

- `TestEndToEnd_UpWithRefRefreshesPRHead` (`cmd/plax/e2e_test.go`,
  Postgres-gated) — seed a bare origin with `refs/pull/7/head`; `up --ref 7`;
  capture the worktree HEAD and the stderr line; advance the remote PR ref;
  `down` then `up --ref 7`; assert the second worktree is at the new head and
  the stderr line shows it.
- `TestEndToEnd_UpWithRefOfflineFallsBack` — with a local PR ref present and
  `origin` pointed at a missing path, `up --ref 7` succeeds, stderr contains
  the fallback warning and the local short SHA, and the worktree is at that
  commit.

The offline case may live in the worktree unit tests if constructing a
second real instance would duplicate too much fixture setup; the E2E
assertion is preferred because it proves the warning reaches the user.

## Acceptance criteria

- [ ] After a new push to PR N, `plax up b --ref N` checks out the PR's
      current head even when `refs/pull/N/head` already exists locally.
- [ ] `plax up --ref N` prints the resolved commit SHA in its progress line.
- [ ] With a local ref and an unreachable `origin`, `up --ref N` proceeds and
      warns with the SHA it used.
- [ ] With no local ref and an unreachable `origin`, `up --ref N` fails
      before any side effect, and the error contains no remote URL or
      credentials.
- [ ] An existing instance name or stranded `plax/<name>` branch fails
      before any PR fetch, so a failed `up` cannot mutate `refs/pull/N/head`.
- [ ] SIGINT/SIGTERM during the PR fetch aborts with the context error; it
      never falls back to a stale local ref.
- [ ] Explicit `refs/pull/N/head` refreshes; other explicit `refs/...`
      inputs remain local-only.
- [ ] `status` continues to measure code drift against the live PR head
      (`BaseRef`); refreshing that shared ref can report an existing instance
      as behind, and `BaseCommit` preserves the commit it booted from.
- [ ] A revision that cannot be peeled to a commit (such as a tag pointing
      at a tree) fails in `ResolveRef` before any side effect.
- [ ] Branch, tag, SHA, and `--parent` resolution are unchanged; annotated
      tags report and check out their commit SHA.
- [ ] Branch creation uses `CreateFromCommit` with the resolved SHA for
      `--ref`, so the printed SHA matches the worktree and a ref that moves
      after resolution cannot change the checkout.
- [ ] The offline fallback warning is a fixed sentence with a short SHA and
      never includes git fetch output or a remote URL.
- [ ] Unit tests pass with the race detector; the configured E2E scenario
      passes; `gofmt`, `go vet`, `golangci-lint`, and `make check` pass.
- [ ] Guide, manual, design doc, plan 12, and the plan index describe the new
      behavior and the recorded-base code-drift semantics.

## Dependencies

No new external modules.

- Standard library: `context` (cancellation-aware fetch), `os/exec`
  (fetch and rev-parse), `strconv` (PR parsing, already imported), `strings`
  (prefix/trim handling), and `regexp` if the explicit pull-ref matcher is
  implemented as a pattern.
- Existing internal packages: `pkg/worktree`, `pkg/instance`, `pkg/status`,
  and the existing `github.com/alecthomas/kong` CLI structs.
- No `gh` dependency: `git fetch origin +refs/pull/N/head:...` works with
  any remote that exposes pull refs, and the fallback covers no-network use.
