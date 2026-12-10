# Plan 26 — Process boot-commit drift detection

## Objective

Record the worktree commit each native blueprint process booted from, then
flag processes whose boot commit differs from the worktree's current HEAD in
`plax status` and `plax verify` (issue
[#96](https://github.com/apollopower/plax/issues/96)).

**Out of scope:** no process restart command. The issue's optional
`plax checkout` one-step worktree/migrate/restart flow is separate lifecycle
work and needs its own plan. Empty or missing worktree paths in `resume`,
`verify`, and `status` are a pre-existing record-integrity problem tracked in
[#98](https://github.com/apollopower/plax/issues/98); this plan only avoids
introducing a new cwd-relative git read in its own check.

**Deliberate trade-off:** any HEAD movement counts, including a normal
`git commit`; the running process did not start from the current commit.
This keeps a reset to a newer PR head detectable. The consequence and the
advisory alternative are recorded under "Any HEAD movement counts".

## Package layout

```text
pkg/registry/
  registry.go        # InstanceRecord.ProcessCommits (optional, backward compatible)
  registry_test.go   # old-record load and new-field round trip
pkg/instance/
  up.go              # record the worktree HEAD before spawning processes
  up_test.go         # boot commits recorded for every started process
  resume.go          # refresh boot commits on restart
  suspend_test.go    # resume replaces or clears stale boot commits
pkg/verify/
  verify.go          # CheckProcessCommits check
  verify_test.go     # healthy, drifted, legacy, partial, and unknown-head cases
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

The registry owns the persisted snapshot. `up`/`resume` own writing it.
`verify` owns the comparison and check result. `status` reuses the same check
through its existing live-health path, so `status`, `ls`, and `verify` agree.

## Type specifications

### `pkg/registry`

```go
type InstanceRecord struct {
    // ... existing fields ...

    // ProcessCommits records the worktree HEAD each native process booted
    // from, keyed by blueprint process name. Missing or empty on records
    // written before this field existed.
    ProcessCommits map[string]string `json:"process_commits,omitempty"`
}
```

No registry version bump: `omitempty` makes old records load unchanged. A
missing or empty map means detection is unavailable: the commit check
produces no result and the other live checks decide health. Keys are process
names; values are full 40-hex commit SHAs.

### `pkg/verify`

```go
// CheckProcessCommits compares each active process's recorded boot commit
// with the worktree's current commit. currentCommit == "" means the worktree
// HEAD could not be read; no results are produced. Entries with an empty
// boot commit are ignored. active is the current blueprint process-name set;
// entries not in active are ignored because that process was removed.
//
// Coverage requires every name in active to have a non-empty entry. If
// bootCommits is non-empty but misses an active name or holds an empty
// value, the snapshot is incomplete: return no results rather than a
// partial pass. An empty active set also returns no results.
func CheckProcessCommits(currentCommit string, bootCommits map[string]string, active map[string]bool) []CheckResult
```

The check name is `process-commit`. A drifted process gets:

```text
process <name> started at <short boot sha> but worktree is at <short current sha> — suspend and resume to restart
```

A clean set gets one pass result:

```text
all <N> process(es) booted from the current worktree HEAD
```

Both callers resolve HEAD themselves with the existing
`worktree.WorktreeHead(rec.WorktreePath)` and skip the check when the path is
empty or the lookup errors. `verify` imports `pkg/worktree`; that is safe
because `worktree` imports no internal packages, so there is no cycle.

## Algorithms

### Recording boot commits in `up`

```text
1. After the worktree exists and before any process spawns:
   _, bootCommit, err := worktree.WorktreeHead(worktreePath)
   ⚠ On error, warn to stderr and set bootCommit = "". Detection is
     unavailable, but provisioning still succeeds.
2. Spawn processes exactly as today.
3. For each process that spawned successfully AND bootCommit != "",
   set processCommits[proc.Name] = bootCommit.
   ⚠ Never insert an empty value. A map with `""` entries would compare
     against the real HEAD and report false drift; an absent map is the
     explicit "no detection" signal.
4. Persist ProcessCommits alongside PIDs and PIDStarts in the registry
   record.
```

⚠ The commit is read once, before spawning. Reading it per process adds N
`git rev-parse` calls and can record different commits if the worktree moves
mid-`up`; one pre-spawn snapshot is the honest description of the boot.

⚠ Failed spawns are omitted from `ProcessCommits`, matching `PIDs`.
Rollback needs no new cleanup: the record is written only after the settle
check passes.

### Recording boot commits in `resume`

```text
1. After the suspended instance passes its existing port/container/env
   checks: if rec.WorktreePath == "", skip the commit lookup (do not call
   WorktreeHead with an empty path). Otherwise resolve the worktree HEAD
   once, with the same warn-and-continue rule.
2. Restart containers and spawn processes.
3. Set processCommits := nil before the process block, then repopulate it
   for every started process. Replacing the stored map unconditionally
   drops entries for processes that no longer exist; a blueprint edit that
   removes all native processes clears the field instead of leaving stale
   drift.
   ⚠ Use the same skip-empty rule: a failed HEAD lookup leaves the map
     empty rather than storing `""`.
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
    c. active := process names declared by deps.Blueprint.Processes;
       if len(active) == 0 → no results (never "all 0 processes").
       append CheckProcessCommits(current, rec.ProcessCommits, active).
       ⚠ Entries for a process removed from the blueprint are ignored here,
         even if the persisted map still contains them until resume.
       ⚠ Adding a process silences the whole check until resume because the
         snapshot no longer covers every active name. That is deliberate:
         a partial pass would hide drift in the existing processes.
 3. Existing database checks and health save.
```

⚠ Empty `ProcessCommits` (old record, no native processes, or a failed boot
or current HEAD read) produces no results and does not change health. An
empty value for an active process makes the whole snapshot incomplete, so it
also produces no result rather than a partial pass. A non-empty map that does
not cover every active process is likewise treated as an incomplete
snapshot.

### Comparison in `status`

```text
LiveHealth:
 1. Suspended → Unknown, unchanged.
 2. If rec.WorktreePath == "" → skip the process-commit check; do not call
    WorktreeHead with an empty path. Otherwise resolve HEAD; on error, skip.
 3. results := CheckServices(...) + CheckProcesses(...)
    active := process names declared by bp.Processes
    if len(active) == 0 → no process-commit result
    else results += CheckProcessCommits(current, rec.ProcessCommits, active)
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

Suspend + resume writes the current HEAD into every process entry and
restarts the workloads, so both `status` and `verify` clear on the next call.
A `git reset` to the same commit, or a `git checkout` of another branch at
the same commit, is not drift because the code is identical.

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
| Worktree HEAD unreadable during `up`/`resume` | Warn → spawn anyway with no boot commits; later checks cannot detect the absence |
| Process spawn fails | Omit that process from PIDs, PIDStarts, and ProcessCommits → existing rollback |
| Record predates `ProcessCommits` | Skip the check → no new drift for old instances |
| No native processes | Skip the check → no result |
| Worktree path empty | Skip the process-commit check without running git; the broader record bug is [#98](https://github.com/apollopower/plax/issues/98) |
| Worktree HEAD unreadable during status/verify | Skip only this check → other checks still decide health; no process-commit result is fabricated |
| Worktree reset to another commit | `process-commit` fails naming both short SHAs → status drift, verify non-zero |
| Worktree reset back to the boot commit | Check passes → no drift |
| Suspend + resume | Boot commits replaced with the current HEAD → warning clears |
| Suspended instance | Runtime checks, including this one, are skipped |
| Process removed from the blueprint | Stale entry ignored until resume clears it |
| Process added to the blueprint | Incomplete snapshot → no result until resume |
| Process died | Liveness fails; the commit check may also fail → liveness remains the authoritative signal |
| Uncommitted worktree edits | Not detected → documented limitation |

## Tests

### Registry (`pkg/registry/registry_test.go`)

- `TestRegistry_ProcessCommitsRoundTrip` — save/load preserves the map.
- `TestRegistry_OldRecordWithoutProcessCommitsLoads` — a version-1 record
  without the field loads with a nil map and saves unchanged.

### Verification (`pkg/verify/verify_test.go`)

- `TestVerify_ProcessCommits_Healthy` — every active process's recorded
  commit equals the current commit → one passing result.
- `TestVerify_ProcessCommits_Drifted` — one process has a different commit →
  a failing result naming the process and both short SHAs.
- `TestVerify_ProcessCommits_ForwardCommitDrifts` — a commit made on top of
  the boot commit still fails, documenting the conservative rule.
- `TestVerify_ProcessCommits_RemovedProcessIgnored` — a persisted entry whose
  name is absent from the current blueprint process set does not fail.
- `TestVerify_ProcessCommits_PartialMapSkipped` — a non-empty map missing an
  active process's entry produces no results, never a partial pass.
- `TestVerify_ProcessCommits_EmptyActiveNoResults` — an empty blueprint
  process set produces no results even when stale map entries remain.
- `TestVerify_ProcessCommits_LegacyRecordSkipped` — nil/empty map → no
  results.
- `TestVerify_ProcessCommits_EmptyValueIncomplete` — an active process whose
  entry is `""` makes the snapshot incomplete: no results, never a partial
  pass.
- `TestVerify_ProcessCommits_UnknownHeadSkipped` — empty current commit → no
  results.
- `TestVerify_RunVerify_ProcessCommitDriftIsUnhealthy` — a running record
  with a drifted boot commit marks the instance unhealthy and returns a
  `VerificationError`.
- `TestVerify_RunVerify_EmptyWorktreePathSkipsProcessCommits` — a running
  record with a non-empty map but no worktree path produces no
  `process-commit` result and never runs git in the caller's cwd.
- `TestVerify_RunVerify_SuspendedSkipsProcessCommits` — a suspended record
  with a drifted map produces no `process-commit` result.

### Lifecycle (`pkg/instance/up_test.go`, `pkg/instance/suspend_test.go`)

- `TestInstance_Up_RecordsProcessCommits` — each started process's entry
  equals the worktree HEAD captured before spawn.
- `TestInstance_Resume_ReplacesProcessCommits` — reset the worktree, resume,
  and confirm every entry is the new HEAD.
- `TestInstance_Resume_NoProcessesClearsProcessCommits` — remove every native
  process from the blueprint, resume, and confirm the stored map is cleared
  rather than left stale.

### Status (`pkg/status/status_test.go`)

All cases must set `State: registry.StateRunning`; `reportDeps` creates a
suspended record, and `LiveHealth` returns `Unknown` for suspended instances
before any check runs.

- `TestStatus_Health_FlagsStaleProcessCommit` — a running record whose boot
  commit is the parent commit, with the worktree reset to a new commit →
  `Health.Level == Drift` with the stale detail.
- `TestStatus_Health_ProcessCommitCurrent` — a running record whose boot
  commit matches HEAD; the single passing `process-commit` result keeps
  health `OK`.
- `TestStatus_Health_LegacyRecordNoProcessCommits` — a running record without
  the field plus a live TCP listener/port so the other checks pass → `OK`
  with no `process-commit` result.
- `TestStatus_Health_EmptyWorktreePathSkipsProcessCommitCheck` — a running
  record with boot commits but an empty worktree path does not run git in the
  caller's cwd; the remaining checks decide health.

### End-to-end (`cmd/plax/e2e_test.go`, Postgres-gated)

- `TestEndToEnd_StatusFlagsStaleProcessCommit` — `up` an instance with a
  long-running process; `git reset --hard <other commit>` inside its
  worktree; `status` reports health drift with both SHAs; `verify` exits 1
  with `process-commit`; `suspend` + `resume`; `verify` exits 0.

## Acceptance criteria

- [ ] `plax up` records the pre-spawn worktree HEAD for every successfully
      started native process.
- [ ] `plax resume` replaces the boot commits with the current worktree HEAD
      and clears stale entries when the blueprint has no native processes.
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
- [ ] A process removed from the blueprint is not reported stale; a non-empty
      map that misses an active process's entry or holds an empty value is
      treated as an incomplete snapshot, never a partial pass.
- [ ] A normal forward commit also reports process-commit drift, and that
      consequence is documented and tested.
- [ ] Registry, verify, lifecycle, status, and configured E2E tests pass with
      the race detector; `gofmt`, `go vet`, `golangci-lint`, and `make check`
      pass.
- [ ] Guide, manual, and plan index document the new check and the
      commit-only (not working-tree) limitation.

## Dependencies

No new external modules.

- Standard library: `sort` and `strings` for deterministic check ordering and
  short-SHA rendering, plus the existing `fmt`.
- Existing internal packages: `pkg/registry` for the persisted field,
  `pkg/instance` for recording, `pkg/verify` for the comparison, `pkg/status`
  for live health, and `pkg/worktree` for `WorktreeHead`.
- No process-manager, filesystem-watcher, or content-hashing dependency is
  introduced.

## Split-out follow-up

| Issue | Why it is not in this plan |
|---|---|
| [#98](https://github.com/apollopower/plax/issues/98) empty/missing worktree path handling | Pre-existing record-integrity bug in `resume`, `verify`, and `status`; this plan only avoids a new git read in its own check |
