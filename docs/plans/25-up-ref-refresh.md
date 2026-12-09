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
  instance.go        # Deps.ResolvedCommit for the up summary
  up.go              # "from <source> @ <short sha>" progress line
cmd/plax/
  main.go            # consume RefResolution; print the non-fatal warning
  e2e_test.go        # configured E2E: PR head advances between two ups
cmd/plax/guide.md    # --ref always-current semantics
docs/
  manual.md                    # --ref semantics and resolution output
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

    // Commit is the full 40-hex commit Ref resolves to. Empty only when
    // Ref is empty.
    Commit string

    // Warning is a non-fatal resolution warning, such as a PR ref served
    // from a stale local ref after a failed refresh. Empty when clean.
    Warning string
}

// ResolveRef resolves a user-supplied ref string. PR numbers always attempt
// a forced fetch of refs/pull/<N>/head; if that fetch fails and a local ref
// exists, the local resolution is returned with Warning set.
func ResolveRef(repoRoot, ref string) (RefResolution, error)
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

## Algorithms

### Ref resolution

```text
ResolveRef(repoRoot, ref) -> (RefResolution, error)

1. ref == "" → {"", "", ""}, nil.
2. Classify the input:
   a. bare integer or "pr/<integer>" → PR number N.
   b. explicit "refs/pull/<integer>/head" → also PR number N. A pull head is
      mutable, so an explicit form gets the same refresh as a bare number.
   c. "pr/<non-integer>" or a malformed pull ref → error, unchanged wording.
   d. anything else → non-PR path below.
3. PR path:
   a. fetchRef := "refs/pull/" + N + "/head".
   b. Run:
        git fetch origin +refs/pull/N/head:refs/pull/N/head
      ⚠ The leading "+" is required. A force-pushed PR head must replace
        the local ref; a plain fetch refuses a non-fast-forward update.
   c. Fetch succeeded: resolve fetchRef to a full SHA and return
      {Ref: fetchRef, Commit: sha, Warning: ""}.
   d. Fetch failed and RefExists(fetchRef):
      resolve the local ref and return
      {Ref: fetchRef, Commit: localSHA,
       Warning: "could not refresh PR #N (<cause>); using local
                 refs/pull/N/head at <short sha>"}.
   e. Fetch failed and no local ref: return the existing
      "cannot fetch PR #N — does the remote have a PR with that number?"
      error. No partial resolution.
4. Explicit "refs/..." that is not a pull head: verify as today, then
   resolve the selected ref to a full SHA.
5. Branch, tag, or commit SHA: use the existing local-then-origin/ rule,
   then resolve the selected ref to a full SHA.
   ⚠ A revision that resolves to an object but not a commit (for example a
     tag pointing at a tree) fails during `git branch`, exactly as today.
```

⚠ A failed refresh must never silently reuse the local ref. The warning is
the contract that lets the caller see which commit it booted.

⚠ If the fetch succeeds but the fetched ref cannot be resolved (corrupt or
racing ref update), return an error rather than falling back to the previous
local value.

⚠ Do not delete `refs/pull/*` on `down`. Cleanup is unnecessary once every
`up` refreshes, and deleting a ref would make an offline retry impossible.

⚠ `git fetch` diagnostics may include the remote URL. Keep the warning to
the first useful line, matching the existing fetch-error convention, and do
not add a new credential-bearing dump.

### Up wiring

```text
runUp:
 1. res, err := worktree.ResolveRef(root, cmd.Ref)
 2. err != nil → return before buildDeps or any side effect.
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
worktree and through the registry's `BaseCommit`.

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
- Branch, tag, SHA, and `--parent` behavior is unchanged.
- No new flags, stdout records, or JSON output. Existing exit-code rules hold.

## Error handling

| Failure mode | Expected behavior |
|---|---|
| PR ref fetch fails, local ref exists | Warn with local SHA and fetch cause → proceed; no silent stale boot |
| PR ref fetch fails, no local ref | Existing "cannot fetch PR #N" error → exit 1 before side effects |
| `origin` remote missing | Same fallback/error split as any fetch failure |
| PR number is not an integer | Existing `--ref` parse error → exit 1 |
| Fetch succeeds, ref is not resolvable | Error → exit 1; never reuse the pre-fetch value |
| PR force-pushed (non-fast-forward) | Forced fetch updates the local ref → new head is used |
| Explicit non-pull `refs/...` | Verified locally as today → no network access |
| Local ref is current | Fetch updates it in place → same SHA, no warning |
| User is offline with a local ref | Warning plus the SHA used → provisioning continues |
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
- `TestWorktree_ResolveRefExplicitPullRefRefetches` — `refs/pull/7/head`
  input follows the PR refresh path.
- `TestWorktree_ResolveRefExplicitNonPullRefNotFetched` — `refs/heads/main`
  is verified locally, not fetched.
- `TestWorktree_ResolveRefReturnsCommitForBranchTagSHA` — branch, tag, and
  full/abbreviated SHA inputs all populate `Commit` with a 40-hex SHA.
- `TestWorktree_ResolveRefEmptyHasNoCommit` — the empty ref returns the zero
  resolution.
- Update the existing `ResolveRef` tests to assert `Ref` and `Commit` on the
  new result type; rename them only if the signatures change materially.

### CLI / end-to-end tests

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
      before any side effect.
- [ ] Explicit `refs/pull/N/head` refreshes; other explicit `refs/...`
      inputs remain local-only.
- [ ] Branch, tag, SHA, and `--parent` resolution are unchanged.
- [ ] Unit tests pass with the race detector; the configured E2E scenario
      passes; `gofmt`, `go vet`, `golangci-lint`, and `make check` pass.
- [ ] Guide, manual, plan 12, and the plan index describe the new behavior.

## Dependencies

No new external modules.

- Standard library: `os/exec` (fetch and rev-parse), `strconv` (PR parsing,
  already imported), `strings` (prefix/trim handling), and `regexp` if the
  explicit pull-ref matcher is implemented as a pattern.
- Existing internal packages: `pkg/worktree`, `pkg/instance`, and the
  existing `github.com/alecthomas/kong` CLI structs.
- No `gh` dependency: `git fetch origin +refs/pull/N/head:...` works with
  any remote that exposes pull refs, and the fallback covers no-network use.
