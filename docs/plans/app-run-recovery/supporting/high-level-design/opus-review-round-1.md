**Verdict: revise**

The direction is sound. Auto-allocated IDs plus `--run-id-file` is a good simplification over a reserve handshake, and per-deployment history files are the right scope. But several design claims do not hold against the current code. The most serious: an orphaned run gets force-killed by unrelated commands, "read-only" inspection relies on a lease probe that deletes files, and changing a retention setting would force a rebuild. The plan also leaves out several code paths that discard ownership today.

## Findings

### Major

**M1. An orphaned workload is force-killed by the next unrelated command, but the HLD treats it as still inspectable and stoppable.**
- HLD §2.3 step 4 and §3.4 assume a run stays "active" after its client is lost, until the caller decides to stop it.
- In the code, the queue entry's lease is a kernel lock held by the `reploy app` process. When that process dies, `RecoverLiveRunQueueV1` marks the entry `LiveRunRecoveryAbandonedOwnerV1` (`internal/deploy/live_run_queue_file.go`, around lines 505–528) and schedules cleanup.
- That cleanup runs `docker container rm --force --volumes <name>` (`internal/dockerdeploy/config.go:339`, `live_run_recovery.go:60-90`). It matches by name only and checks no labels.
- Recovery runs on every admission (`live_run_admission.go:99,134`), every `runs stop` (`live_runs.go:119`) and every control admission (`control_admission.go:96,131`, `control_admission_modes.go:123`).
- Result: any other `reploy app` in the same deployment kills the orphan, and its exit is not observed. The window in which the caller can inspect or stop the run is accidental and racy.
- **Fix:** Make a contract decision. Either (a) state that client loss puts the run on a reap path: the next mutating operation stops it with verified absence, and history records `client-lease-lost` plus `exit-unobserved`; or (b) have recovery leave a still-running orphan alone until an explicit `runs stop`. Option (b) changes existing behavior and needs owner sign-off. In both cases, the HLD must route recovery cleanup through the same label/ID/pinned-endpoint checks it promises for `runs stop`. Today it does not do this.

**M2. `inspect` cannot report lease state without side effects, and "read-only listing" is inconsistent.**
- `queueEntryLeaseAbandonedV1` (`internal/deploy/control_lease.go:175-210`) acquires the lease lock, then **removes the lease file** when it finds the lease abandoned.
- HLD §3.1 reason codes include `client-lease-lost`. Producing that code with the existing primitive mutates `.reploy/`. A waiting run whose owner died would otherwise show as `waiting` indefinitely (HLD line 74).
- HLD §3.2 keeps plain-text `runs list` on its existing path. That path calls `recoverLiveRunQueueV1` (`live_runs.go:65`), which commits queue changes and removes lease files. Only `--format json` is described as read-only. Plain-text `list --all` is unspecified.
- **Fix:** Add a non-mutating lease probe (try the lock, release it, delete nothing) and list it in Slice 2 or 3. Make every `runs list` mode read-only, or state explicitly that plain-text `list` stays a mutating legacy observer and that it now also mutates history. The first option is cleaner and fits requirement 5 ("observation alone has no state effects").

**M3. Changing `run_history` settings invalidates the current build.**
- The settings sit in the resolved document (HLD §4.1). `CurrentBuildMatchesRuntimeV1` compares `ResolvedDocumentDigestV1(state.Blueprint)` to `current.Lock.BlueprintDigest` (`internal/dockerdeploy/runtime_readiness.go:193-198`).
- So editing only `limit` or `max_age` makes `reploy app` refuse with "runtime build is missing or stale" until a full rebuild produces a new generation. HLD §4.1 ("restores the defaults on the next `stage`/`install` update") and plan uncertainty #3 understate this.
- **Fix:** Choose and document one option:
  1. Accept that a retention change means a rebuild or new generation, and say so.
  2. Exclude `Environment.Settings` from the build-identity digest. This needs a projection and sign-off on the digest contract.
  3. Store the effective settings outside the build-bound document.

  In every option, normalize an explicit default (`settings: {run_history: {limit: 100}}`) to nil. Otherwise writing the default changes the digest.
- Also document downgrade: older binaries use `DisallowUnknownFields` (`resolved_document_v1.go:53`). They then fail to read `state.json` at all, not only YAML.

**M4. Two non-atomic ownership files; several existing ownership-discarding paths are not covered.**
- HLD §3.4 and plan §1.2 put pinned endpoint, container name and ID in `run-history.json`. Queue and cleanup ownership stay in `live-runs.json`. That is two files written by separate atomic writes, with no stated crash order or reconciliation between them. Requirement 6 also says "avoid a new registry".
- These paths are not in the plan, and they discard ownership or skip history:
  - **Control force/drain path:** `stopActiveLiveRunsForControlV1` (`control_admission_modes.go:240-277`) runs `docker container stop` by name, then `RemoveLiveRunV1`, without verifying absence. This contradicts HLD §3.4 ("never discards ownership before verified absence") and §4.3 (uninstall reconciles).
  - **Generation change while waiting:** `removeAdmittedTransientBeforeCreateV1` (`current_app_command_run.go:230`, `live_run_container.go:435`).
  - **Cancel path:** `cancelLiveRunAdmissionV1` in `live_run_admission.go`.
  - **Uninstall:** the refusal logic is in control admission and the staged/provider uninstall files, not in `terminal_removal_guard.go` (that file holds the terminal-state guard and `commitRemovalQueueLockedV1`). §4.3 and Slice 2 point at the wrong file.
  - **Concurrent writers:** `runs stop` and the live client can both write a terminal result.
- **Fix:** Keep live ownership (endpoint, `container_id`, labels) in `live-runs.json` by extending `LiveRunV1`/`LiveRunContainerCleanupV1`. That mirrors the existing `ControlledSessionOwnershipV1` pattern. Make `run-history.json` a projection of status and terminal facts. Then define:
  - the write order (queue first or history first) and how recovery repairs each crash window;
  - a "first terminal fact wins" rule, so a client that sees exit 137 after `runs stop` cannot overwrite `stopped`;
  - coverage of every path above.

  Also record `container_name` in the queue **before** `docker create`. Today `RecordLiveRunContainerV1` runs after create (`live_run_container.go:354`), so a client crash during create leaks the container: recovery drops the entry with no cleanup.

**M5. `--run-id-file` crash windows leave a file whose run can never be found, and the HLD does not handle it.**
- HLD §2.2.3 says that after a crash post-file, pre-admission, `inspect` returns `found:false` and "nothing ran". The caller cannot tell that apart from "ran and was evicted". With `limit: 0` (allowed in §4.1) every completed run becomes `found:false` at once.
- Admission failures after the file exists also leave no record and an unusable path:
  - conflict without `--wait`;
  - generation changed while waiting;
  - context cancelled during `await`;
  - `ValidateTransientContainerExecutionV1` failure.
- **Fix:** Write a history record (`phase: "admitting"`) under `OperationLock` before creating the file. Settle it as `canceled` / `started:"no"` on every pre-create failure, and let recovery settle orphaned admitting records. A run-ID file then always maps to a definite answer until eviction. Then either set the `limit` floor to ≥1, or document that `found:false` is ambiguous and add `oldest_retained_at` / `evicted_count` to the `found:false` response, so a caller can compare against the file's mtime. Add reason codes for `admission-conflict` and `generation-changed`.

**M6. `inspect` is not bounded, and polling it stalls the deployment.**
- `AcquireExistingOperationLock` takes an exclusive `flock` and waits until the context ends (`operation_lock.go:98+`). HLD §3.1 bounds only the `docker inspect` with `--timeout`; exit code 1 lists "lock timeout", but no lock timeout is defined.
- An agent polling `inspect` holds the deployment lock across a docker inspect of up to 10 s each time. That blocks launches and run completion (step 7 needs the lock).
- **Fix:** Apply `--timeout` to the whole operation, including the lock wait. Snapshot the queue and history under the lock, release it, then probe the engine without the lock and report `observed_at`. Also note that `AcquireExistingOperationLock` opens the lock file `O_RDWR`, so a reader without write permission fails. And a missing `.reploy/` is an error today, so map it explicitly to `found:false` or exit 1.

**M7. `exit_code` is not as reliable as "natively observed" implies, and `--rm` destroys the reliable source.**
- `docker start --attach` exit status mixes container exit codes with CLI and attach failures. `runTemporaryContainerCommand` already notes that an attach failure "does not prove that the container has stopped" (`config.go:~214`).
- With `--rm` (`command_execution.go:219`), `.State.ExitCode` is never available, which is why every post-crash run ends `exit-unobserved`.
- **Fix:** Either label `exit_code` honestly (source: `client-observed`) and leave it null when attach failed, or evaluate dropping `--rm`. Dropping it would mean explicit inspect → record `State.ExitCode`/`FinishedAt` → remove with verification. That fixes post-crash exit recovery; the cost is relying on the existing cleanup inventory for stopped containers. Make this an explicit owner decision rather than an unstated choice.

### Minor

- **m1. Uncertain-create absence is not final.** Docker can finish an in-flight `create` after the client dies. `stop` can see the container absent, settle `verified-absent`, and later a created-but-never-started container appears and leaks. Settle uncertain-create only after confirming the lease is lost and re-inspecting, or document the residual leak.
- **m2. Some unresolved records have no way out.** Two cases never resolve:
  - containers created by an older binary have no `io.reploy.app.*` labels, so they fail label verification;
  - legacy cleanup entries have no recorded endpoint, and HLD §3.3 says "no fallback".

  They stay unresolved permanently and count toward the 256 cap. Define a legacy rule. The controlled-session code uses `resolveLegacyDockerEndpoint` (`live_run_recovery.go:161-171`). Or provide an explicit operator `forget` that does not claim settlement.
- **m3. Shell runs and controlled sessions are undefined.** `runs stop` today also handles `kind: shell` and controlled sessions (`live_runs.go:133-149`). The HLD defines new stop semantics only for `kind: app`. State the behavior for the other kinds, and say whether they appear in history or `list --all`.
- **m4. One file holding all history may be large.** With `limit` up to 10,000 and 8 KiB per record, the single file can reach ~80 MB, rewritten with fsync about four times per run under the lock. Cap `limit` (for example 1,000) or measure first.
- **m5. `--run-id-file` details are missing:**
  - File ownership when reploy runs elevated (`fsowner` exists for this). A root-owned 0600 file is unreadable to the caller.
  - Temp-file naming and leftovers after a crash.
  - What an empty file means on the `O_EXCL` fallback (it should mean "not admitted").
  - The file is written under `OperationLock` to a path that may be slow, such as NFS.
  - A note that Windows `os.Link` also exists; this is a nit.
- **m6. Public contract gaps:**
  - No JSON schema name or text format for `runs stop`.
  - No column layout for `list --all`.
  - `reploy app` reploy-side failures and workload exit 1 share an exit code (worth a documented note).
  - `--docker-timeout` is a preflight timeout, but HLD §3.1/§3.3 reuse it as an overall deadline.
  - The final publish in `stop` should use `context.WithoutCancel` with a short grace period, so the deadline does not drop it.
- **m7. Portability claims.** macOS CI smoke uses `--docker-mode optional` (`ci.yml:227-239`), so macOS Docker behavior is unproven, as on Windows. Say so, as HLD §5 already does for Windows.
- **m8. Multi-identity overlap list is incomplete.** It is missing `control_admission.go`, `control_admission_modes.go`, `live_run_admission.go`, `control_lease.go`, `live_run_mapped.go` and `mapped_entry_adapter.go`.

### Nits

- `requirements.md` line 3 still says "approval pending", while `supporting/requirements/approval-record.md` records approval. Its SHA matches the HLD's (`92d26ff8…`).
- The collision retry checks only retained IDs; an evicted ID could be reused. The chance is negligible at 64 random bits; note it.
- Phase is unspecified when an `--rm` container is found already absent: native exit or stopped? Use `unknown` with `exit-unobserved`.

## Sizing and plan assessment

- **Slice order:** Fine overall, but split Slice 4. Read-only `inspect`/`list` should ship before the `stop` rework. Sequence the M3 digest decision before Slice 1 is finalized.
- **Missing work:**
  - non-mutating lease probe (`control_lease.go`);
  - history and ownership integration in `control_admission_modes.go` (force/drain) and `live_run_admission.go` (cancel);
  - corrected uninstall integration in the control-admission and removal files, not `terminal_removal_guard.go`;
  - recording container name before create, plus queue schema extension (`live_run_queue*.go`);
  - the build-digest decision;
  - legacy endpoint and label handling;
  - `runs --help` and CLI docs;
  - native macOS/Windows tests for the run-ID-file helper's fallback branches.
- **Estimates:** Production 1,200–1,800 is low once these are added. Expect roughly **1,600–2,400 prod/docs**. Tests 2,030–3,120 look low too, given the fault-injection matrix (each crash window × writer precedence × legacy entries). Expect roughly **2,600–3,800 test**.
- **Uncertainty:** Remains high until M1 (reap versus preserve orphans) and M4 (where ownership lives) are decided. Those choices drive most of the remaining variance.

I made no file changes, ran no containers, and spawned no subagents.
