# Plan 26 — Process boot-commit drift detection

## Objective

Record the worktree commit the native blueprint processes booted from, then
flag when it differs from the worktree's current HEAD in `plax status` and
`plax verify` (issue
[#96](https://github.com/apollopower/plax/issues/96)).

**Out of scope:** no process restart command. The issue's optional
`plax checkout` one-step worktree/migrate/restart flow needs its own plan.
Empty or missing worktree paths in `resume`, `verify`, and `status` are a
pre-existing record-integrity problem tracked in
[#98](https://github.com/apollopower/plax/issues/98); this plan only avoids
introducing a new cwd-relative git read in its own check.

**Deliberate trade-off:** any HEAD movement counts, including a normal
`git commit`; the running process did not start from the current commit.
This keeps a reset to a newer PR head detectable. The consequence and the
advisory alternative are recorded under "Any HEAD movement counts".

**One value, not a map:** `up` and `resume` start every native process in a
single phase, so one worktree HEAD describes the whole set. Per-process
values would only matter if Plax could restart an individual process, which
it cannot today.

## Package layout

```text
pkg/registry/
  registry.go        # InstanceRecord.ProcessCommit (optional, backward compatible)
  registry_test.go   # old-record load and new-field round trip
pkg/instance/
  up.go              # record the pre-spawn worktree HEAD
  up_test.go         # the field is set for started processes
  resume.go          # refresh or clear the boot commit on restart
  suspend_test.go    # resume replaces/clears the boot commit
pkg/verify/
  verify.go          # CheckProcessCommit
  verify_test.go     # healthy, drifted, legacy, and unknown-head cases
pkg/status/
  status.go          # include the check in LiveHealth
  status_test.go     # health drift after a worktree reset
pkg/worktree/
  git.go             # unchanged; verify/status call its existing WorktreeHead
cmd/plax/
  main.go            # suspended verify note includes process-commit
  guide.md           # drift model and verify battery
docs/manual.md       # drift model and verify battery
docs/plans/index.md  # phase 26 inventory entry
```

The registry owns the persisted value. `up`/`resume` own writing it.
`verify` owns the comparison. `status` reuses the same check through its live
health path, so `status`, `ls`, and `verify` agree.

## Type specifications

### `pkg/registry`

```go
type InstanceRecord struct {
    // ... existing fields ...

    // ProcessCommit is the worktree HEAD the native processes booted from.
    // Empty when the instance has no native processes or the HEAD lookup
    // failed. Missing on records written before this field existed.
    ProcessCommit string `json:"process_commit,omitempty"`
}
```

No registry version bump: `omitempty` makes old records load unchanged. An
empty value means detection is unavailable: the check produces no result and
the other live checks decide health.

### `pkg/verify`

```go
// CheckProcessCommit compares the native processes' boot commit with the
// worktree's current commit. Empty boot or current commits mean detection is
// unavailable and produce no result. A match produces one passing result; a
// mismatch produces one failure.
func CheckProcessCommit(currentCommit, bootCommit string) []CheckResult
```

The check name is `process-commit`. A mismatch gets:

```text
native processes started at <short boot sha> but worktree is at <short current sha> — suspend and resume to restart
```

A match gets:

```text
native processes booted from the current worktree HEAD
```

Both callers resolve HEAD themselves with the existing
`worktree.WorktreeHead(rec.WorktreePath)` and skip the check when the path is
empty or the lookup errors. `verify` imports `pkg/worktree`; that is safe
because `worktree` imports no internal packages, so there is no cycle.

## Algorithms

### Recording the boot commit in `up`

```text
1. After the worktree exists and before any process spawns, if the blueprint
   has native processes:
   _, bootCommit, err := worktree.WorktreeHead(worktreePath)
   ⚠ On error, warn to stderr and leave bootCommit empty. Detection is
     unavailable, but provisioning still succeeds.
2. Spawn processes exactly as today.
3. If at least one process started and bootCommit != "", record
   ProcessCommit = bootCommit. Otherwise leave it empty.
4. Persist ProcessCommit alongside PIDs and PIDStarts.
```

⚠ The commit is read once, before spawning. Reading it per process adds N
`git rev-parse` calls and can record different commits if the worktree moves
mid-`up`; one pre-spawn snapshot is the honest description of the boot.

⚠ Never store an empty value as a signal. Empty means "no detection"; the
check treats it as unavailable rather than as drift.

### Recording the boot commit in `resume`

```text
1. Run the existing resume sequence unchanged: start containers, then run the
   existing env checks.
2. Immediately before spawning native processes: set ProcessCommit = "";
   if rec.WorktreePath == "", skip the lookup (do not call WorktreeHead with
   an empty path). Otherwise resolve the worktree HEAD once, with the same
   warn-and-continue rule.
3. Spawn processes.
4. Set ProcessCommit to the resolved commit only if at least one native
   process started.
   ⚠ This clears a stale value when the blueprint no longer declares native
     processes, and after a failed HEAD lookup.
```

⚠ An empty `WorktreePath` can make resume derive `.env` and process
directories from the caller's cwd. That is a pre-existing bug tracked in
[#98](https://github.com/apollopower/plax/issues/98); this plan only avoids a
new git read and does not claim to fix resume's path handling.

### Comparison in `verify`

```text
RunVerify:
 1. Existing static env and dependency checks.
 2. If rec.State == StateRunning:
    a. Existing TCP probe (when RuntimeChecks) and process liveness.
    b. If rec.WorktreePath == "" → skip the process-commit check and do not
       run git. Otherwise resolve HEAD with worktree.WorktreeHead.
       ⚠ err != nil → also skip this check; do not manufacture a second
         unhealthy reason. The missing path itself is [#98].
    c. append CheckProcessCommit(current, rec.ProcessCommit).
 3. Existing database checks and health save.
```

Empty `ProcessCommit` (old record, no native processes, or a failed boot or
current HEAD read) produces no results and does not change health.

### Comparison in `status`

```text
LiveHealth:
 1. Suspended → Unknown, unchanged.
 2. If rec.WorktreePath == "" → skip the process-commit check; do not call
    WorktreeHead with an empty path. Otherwise resolve HEAD; on error, skip.
 3. results := CheckServices(...) + CheckProcesses(...)
    results += CheckProcessCommit(current, rec.ProcessCommit)
 4. Any failed result → Drift; the detail joins the failures, so the stale
    process message appears verbatim in `plax status` and drives `plax ls`
    to unhealthy.
```

`status` remains read-only: it performs `git rev-parse` but never writes the
registry.

### Any HEAD movement counts

A normal `git commit` in the worktree also moves HEAD and flags
`process-commit` drift, even though the commit itself does not rewrite the
files the process already loaded. This is deliberate and matches issue #96's
acceptance ("an instance whose HEAD hasn't moved reports no drift"):

- The observed failure was `git reset --hard` to a newer PR head, which can
  be a descendant of the boot commit. A descendant-only rule
  (`git merge-base --is-ancestor`) would miss exactly that case.
- Without a snapshot of the files the process loaded, no commit-based check
  can distinguish a hot-reloaded forward commit from a stale process.
- The signal is conservative: "the process did not start from the current
  commit." Document the commit-then-verify consequence in the guide and
  manual, and test a forward commit.

If that noise is unacceptable in practice, a follow-up can make
`process-commit` advisory (status drift, verify warning, health unchanged).
This plan keeps it a health failure because #96 asks verify to exit non-zero
and a descendant-only rule would miss a reset to a newer PR head.

### Health after remediation

Suspend + resume writes the current HEAD and restarts the workloads, so both
`status` and `verify` clear on the next call. A `git reset` to the same
commit, or a `git checkout` of another branch at the same commit, is not
drift because the code is identical.

⚠ The check compares commits, not working-tree contents. Uncommitted edits
are not detected; the issue is about moved commits, and dirty-tree detection
would require content hashing beyond this plan.

⚠ Containers are not tracked. They run images and never execute the
worktree, so a worktree commit change cannot make them stale.

## CLI specification

No new flags or commands.

- `plax status <name>`: the `health` dimension is `drift` with the stale
  process detail; exit code stays 0 (status is a report).
- `plax ls`: the affected instance shows `unhealthy`.
- `plax verify <name>`: a failed `process-commit` check makes verification
  fail and exits 1, like any other check. `--json` exposes
  `"check": "process-commit"`. The suspended-instance note in
  `cmd/plax/main.go` must include `process-commit` in its skipped-runtime
  list.
- `plax up`/`plax resume`: unchanged output; the record gains the optional
  field.
- `plax down`, `plax exec`, and `plax attach`: unchanged.

## Error handling

| Failure mode | Expected behavior |
|---|---|
| Worktree HEAD unreadable during `up`/`resume` | Warn → spawn anyway with an empty boot commit; later checks cannot detect the absence |
| Process spawn fails | Existing rollback; no record is written |
| Record predates `ProcessCommit` | Skip the check → no new drift for old instances |
| No native processes | Skip the check → no result; resume clears any stale value |
| Worktree path empty | Skip the process-commit check without running git; the broader record bug is [#98](https://github.com/apollopower/plax/issues/98) |
| Worktree HEAD unreadable during status/verify | Skip only this check → other checks still decide health; no result is fabricated |
| Worktree reset to another commit | `process-commit` fails naming both short SHAs → status drift, verify non-zero |
| Worktree reset back to the boot commit | Check passes → no drift |
| Suspend + resume | Boot commit replaced with the current HEAD → warning clears |
| Suspended instance | Runtime checks, including this one, are skipped |
| Process died | Liveness fails; the commit check may also fail → liveness remains the authoritative signal |
| Uncommitted worktree edits | Not detected → documented limitation |

## Tests

### Registry (`pkg/registry/registry_test.go`)

- `TestRegistry_ProcessCommitRoundTrip` — save/load preserves the field.
- `TestRegistry_OldRecordWithoutProcessCommitLoads` — a version-1 record
  without the field loads with an empty value and saves unchanged.

### Verification (`pkg/verify/verify_test.go`)

- `TestVerify_ProcessCommit_Healthy` — equal boot and current commits →
  one passing result.
- `TestVerify_ProcessCommit_Drifted` — different commits → a failing result
  naming both short SHAs.
- `TestVerify_ProcessCommit_ForwardCommitDrifts` — a commit made on top of
  the boot commit still fails, documenting the conservative rule.
- `TestVerify_ProcessCommit_EmptyBootSkipped` — empty boot commit → no
  result.
- `TestVerify_ProcessCommit_EmptyCurrentSkipped` — empty current commit → no
  result.
- `TestVerify_RunVerify_ProcessCommitDriftIsUnhealthy` — a running record
  with a drifted boot commit marks the instance unhealthy and returns a
  `VerificationError`.
- `TestVerify_RunVerify_EmptyWorktreePathSkipsProcessCommit` — a running
  record with a boot commit but no worktree path produces no result and
  never runs git in the caller's cwd.
- `TestVerify_RunVerify_SuspendedSkipsProcessCommit` — a suspended record
  with a drifted boot commit produces no `process-commit` result.

### Lifecycle (`pkg/instance/up_test.go`, `pkg/instance/suspend_test.go`)

- `TestInstance_Up_RecordsProcessCommit` — the field equals the worktree HEAD
  captured before spawn.
- `TestInstance_Resume_ReplacesProcessCommit` — reset the worktree, resume,
  and confirm the field is the new HEAD.
- `TestInstance_Resume_NoProcessesClearsProcessCommit` — remove every native
  process from the blueprint, resume, and confirm the stale value is cleared.

### Status (`pkg/status/status_test.go`)

All cases must set `State: registry.StateRunning`; `reportDeps` creates a
suspended record, and `LiveHealth` returns `Unknown` for suspended instances
before any check runs.

- `TestStatus_Health_FlagsStaleProcessCommit` — a running record whose boot
  commit is the parent commit, with the worktree reset to a new commit →
  `Health.Level == Drift` with the stale detail.
- `TestStatus_Health_ProcessCommitCurrent` — a running record whose boot
  commit matches HEAD; the single passing result keeps health `OK`.
- `TestStatus_Health_LegacyRecordNoProcessCommit` — a running record without
  the field plus a live TCP listener/port so the other checks pass → `OK`
  with no `process-commit` result.
- `TestStatus_Health_EmptyWorktreePathSkipsProcessCommit` — a running record
  with a boot commit but an empty worktree path does not run git in the
  caller's cwd; the remaining checks decide health.

### End-to-end (`cmd/plax/e2e_test.go`, Postgres-gated)

- `TestEndToEnd_StatusFlagsStaleProcessCommit` — `up` an instance with a
  long-running process; `git reset --hard <other commit>` inside its
  worktree; `status` reports health drift with both SHAs; `verify` exits 1
  with `process-commit`; `suspend` + `resume`; `verify` exits 0.

## Acceptance criteria

- [ ] `plax up` records the pre-spawn worktree HEAD when native processes
      start; it records nothing when there are none.
- [ ] `plax resume` replaces the boot commit with the current worktree HEAD
      and clears it when the blueprint has no native processes.
- [ ] After `git reset --hard <other-sha>`, `plax status` reports the health
      dimension as drift naming the boot and current SHAs, and `plax ls`
      shows the instance unhealthy.
- [ ] In the same state, `plax verify` reports a failed `process-commit`
      check and exits non-zero.
- [ ] After `plax suspend` + `plax resume`, the warning clears and `verify`
      exits 0.
- [ ] An instance whose HEAD has not moved reports no drift.
- [ ] Records written before this change still load and report no process
      drift.
- [ ] Suspended instances skip the check.
- [ ] An empty worktree path skips only the process-commit check; no new
      cwd-relative git read is introduced.
- [ ] A normal forward commit also reports process-commit drift, and that
      consequence is documented and tested.
- [ ] Registry, verify, lifecycle, status, and configured E2E tests pass with
      the race detector; `gofmt`, `go vet`, `golangci-lint`, and `make check`
      pass.
- [ ] Guide, manual, and plan index document the new check and the
      commit-only (not working-tree) limitation.

## Dependencies

No new external modules.

- Standard library: `strings` for short-SHA rendering, plus the existing
  `fmt`.
- Existing internal packages: `pkg/registry` for the persisted field,
  `pkg/instance` for recording, `pkg/verify` for the comparison, `pkg/status`
  for live health, and `pkg/worktree` for `WorktreeHead`.
- No process-manager, filesystem-watcher, or content-hashing dependency is
  introduced.

## Split-out follow-up

| Issue | Why it is not in this plan |
|---|---|
| [#98](https://github.com/apollopower/plax/issues/98) empty/missing worktree path handling | Pre-existing record-integrity bug in `resume`, `verify`, and `status`; this plan only avoids a new git read in its own check |
