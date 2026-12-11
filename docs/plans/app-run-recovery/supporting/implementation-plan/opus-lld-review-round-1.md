# Detailed-plan review, round 1: ordinary app-run recovery

**Verdict: revise.** The plan and inventory follow the approved HLD closely.
They cover every source path I traced, and the slice order and dependencies
work. Three findings must be fixed before approving the detailed plan:

- **L1:** a changed engine behind the same endpoint can produce a false
  "verified absent" result.
- **L2:** the private records cannot be encoded as written, because the shared
  canonical JSON encoder rejects numbers.
- **L3:** the abandon result contradicts the approved `run-abandon-v1` contract.

The remaining findings are minor. **No owner decision is required.** Each fix
follows from approved requirements and the HLD.

## Reviewer identity, scope and limits

- **Reviewer:** the same retained successor-reviewer conversation as the HLD
  rounds (`opus-successor-round-3.md`, `opus-successor-followup-round-4.md`,
  `opus-successor-r4-targeted-recheck.md`). This is an independent review that
  keeps that context. It is not a blind fresh pass.
- **Model metadata:** `claude-opus-5-5` (Opus 5.5), from the session
  environment. The session exposes a numeric reasoning-effort parameter of 15
  and no named level. I do not translate that number into "High" or any other
  named effort.
- **Scope:** a review of the detailed plan only. It does not re-approve the HLD.
  The HLD (`d422a99f…`) and requirements (`8b7cf0c9…`) are treated as approved
  authority.
- **Method:** read-only static reading of the plan, inventory, overview,
  `supporting/implementation-plan/source-and-estimates.md` and
  `authoring-result.md`, plus targeted Go source at baseline `e84d2fa35acf`.
- **Not done:** no containers, credentials, runtime tests, probes, subagents or
  commits. This file is my only write.

## Exact targets (verified before and after)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `implementation-plan.md` | `694f91200028b3b2ce3641c2157e3dfe0464b4dd4c7a2ec0308af2f62154b490` |
| `slices.json` | `3f4adca26240396420896d9b07cff08657de8cd4e403d97b35b5ba2def309e3f` |
| `requirements.md` (authority, unchanged) | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` (authority, unchanged) | `d422a99f975ffe51db76cb4259a3a140ba7af79f7d036958adbcf2a2f951f967` |
| `overview.md` (read) | `e4c66fdbe8466cf17213983f48e7558503d1e64257e70327d469936d35508747` |
| `supporting/implementation-plan/source-and-estimates.md` (read) | `c1d998cf7f04472c21743a78cb577daea89d1bb97a5a0484ab9324ed422bfd12` |

The plan's front matter records the inventory hash `3f4adca2…`, which matches
`slices.json`.

## Findings

### L1 (major; truth of absence claims; no owner decision). A changed daemon behind the same endpoint can look like verified absence

- **References:**
  - Plan 193–199: pin the endpoint; full ID and labels establish identity; "no new daemon identity service".
  - `source-and-estimates.md`, `docker_endpoint.go` row.
  - HLD 406–408 lists "endpoint daemon-identity checks" as finite remaining LLD work.
  - Requirements 127–128: engine changes must not redirect control.
  - The plan's own acceptance includes "engine mismatch".
- **Source:** the pinned value is only the endpoint string.
  - `pinDockerEndpointV1` sets `DOCKER_HOST` and clears `DOCKER_CONTEXT` (`docker_endpoint.go:75-85`).
  - `localDockerEndpointV1` accepts any `unix` or `npipe` path (`docker_endpoint.go:175-186`).
- **Scenario:**
  1. A macOS host switches `/var/run/docker.sock` from Docker Desktop to Colima or OrbStack. On Linux, the equivalent is a daemon reinstall or data reset at the same socket path.
  2. A modern run created on the old daemon is still running there, or its state is unknown.
  3. Stop or recovery runs `inspect <full ID>` at the same path. The new daemon answers "no such container".
  4. The plan records `cleanup_state: verified-absent` and retires the owner.

  That is a false cleanup claim. It violates requirement 3 and the HLD rule that cleanup is verified only by exact positive evidence. Full ID and labels prove identity only when the container is found. They prove nothing when it is absent.
- **Smallest fix:** settle the HLD's LLD item instead of dropping it.
  - Record the engine's own identity at bind time, using an existing CLI query, for example the daemon ID from `docker info`. Store it in the app owner next to the endpoint.
  - Before treating absence as verified, or before any control action, compare it again at the endpoint.
  - On a mismatch or an unavailable identity, report `engine-changed` / `ownership-mismatch` and keep absence `unknown`. Never record verified absence in that case.
  - On each supported engine, qualify that the chosen identity source is stable across daemon restarts and changes on reinstall. If no stable identity exists for some engine, absence there stays `unknown`.

  This uses existing primitives and adds no new service. Expect roughly 30–60 production and 60–100 test lines in slices 2 and 3.

### L2 (major; wire feasibility; small fix). The canonical JSON encoder rejects numbers

- **References:**
  - Plan 67–68: the queue keeps canonical bytes.
  - Plan 75–79: the app entry holds the verified engine exit, finish time and client exit.
  - Plan 102–104: `run-history-v1` holds a "saturating uint64 evicted count", times and `effective_now`.
  - Plan 109: "Use canonical JSON".
- **Source:**
  - The queue is encoded and verified with `canonical.Marshal` (`deploy/live_run_queue.go:171-206`).
  - `canonical.Marshal` rejects every Go numeric type. Its error text says to "encode schema integers as decimal strings" (`canonical/canonical.go:37-38,171-174`).
  - The existing convention is decimal strings (`identity_mapping_*.go`, `image_identity_*.go`) and canonical UTC RFC3339 strings (`controlled_session_incident_receipt.go:81,344-346`).
  - `time.Time` is also not a supported canonical value.
- **Scenario:** an implementer follows the plan with Go `int` or `uint64` exit and counter fields, or with `time.Time` fields. Every commit then fails at runtime. A workaround could also invent a second, non-canonical encoding, which would break the "existing canonical facilities" rule.
- **Smallest fix:** state the private wire rules.
  - Exit codes, counters and seconds are canonical decimal strings with exact round-trip validation (no sign, no leading zeros, explicit range).
  - Timestamps are canonical UTC RFC3339 strings with round-trip checks.
  - The public `run-inspect-v1` and `runs-list-v1` outputs use their own HLD types: integer `exit_code` and times.
  - Recompute the 8 KiB size check from the actual encoded bytes. The plan already requires checking the encoded size.

### L3 (major; LLD contradicts the approved public contract). The abandon result shape

- **References:**
  - Plan 54–56: "Abandon returns a stop-shaped action result with action `none`…; do not count this as `stopped` or `reconciled`."
  - HLD 446–455: `run-abandon-v1` returns `run_id`, `found`, `action` (`abandoned` or `none`), `management_released`, `cleanup_verified` (always false), the retained observation and codes. It exits 0 when retirement is committed. The text says "abandoned; cleanup unverified".
- **Problem:** a successful abandonment would report `action: none` in a stop-shaped result, without `management_released` or `cleanup_verified`. That changes an approved public schema. Callers could not tell a committed retirement from a no-op. Slice 5's acceptance names abandonment but not `run-abandon-v1`.
- **Smallest fix:** in plan 54–56, require exactly `run-abandon-v1`, with `action: abandoned` for a committed retirement and `none` for an idempotent repeat on a still-retained record. Add the schema to slice 5's acceptance. If the intended meaning was "`runs stop` on an already-abandoned run returns `run-stop-v1` with `action: none`", say that separately. That case is fine.

### L4 (minor; ownership gap). Pruning on stage and install has no owning path

- **References:**
  - Plan 164: "Prune on … successful stage/install settings updates".
  - HLD 358: settings updates prune.
- **Source:** stage commits state in `deploy/desired_state.go` (`UpdateDesiredStateV1` path, lines 189–223), through `dockerdeploy/desired_state_stage.go`. Install publishes through `provider_install_run.go` and the install backends.
- **Problem:** no slice lists those files, and no acceptance item tests pruning on stage or install.
- **Smallest fix:** assign stage and install prune integration to slice 2 or slice 3, with paths and acceptance, under the already held lock. Alternatively, state that stage and install call one shared slice-2 prune helper. Either way, prune runs after the state commit, and a prune failure never fails the settings update or deletes live ownership.

### L5 (minor; unnecessary second mechanism and a safety trap). Modern app rows in `Cleanup`

- **References:** plan 70–72: cleanup rows for modern apps reference the owner by run ID.
- **Source:** today every `Cleanup` row is removed by container name with `rm --force`: `recoverLiveRunQueueWithinV1` (`live_run_recovery.go:60-90`) and `TemporaryContainerCleanupCommand` (`config.go:339-341`). `Cleanup` rows are validated, sorted and deduplicated by container name (`live_run_queue.go:238-243`, `live_run_queue_file.go` dedup).
- **Problem:**
  - Keeping a pointer row for each modern owner duplicates state that `AppInvocations` already holds (`cleanup_state: pending`).
  - It creates two records that must stay consistent.
  - Any path that still iterates `Cleanup`, such as an unconverted control or teardown branch, would remove a modern container by name. The plan forbids that.
- **Smallest fix:** modern app owners never write `Cleanup` rows. Their own `AppInvocations` entry carries pending cleanup. Keep `Cleanup` for legacy app and shell rows only, and validate that no `Cleanup` row names a run ID present in `AppInvocations`. This is simpler, and it removes the name-based hazard by construction.

### L6 (minor). The terminal cause when the owner disappears after the workload exits

- **References:** plan 228–229 covers only an interrupted owner that died before recording. HLD 136–138 says recovery captures the result of an already-exited container.
- **Gap:** recovery cannot tell a natural exit, an owner's interrupt stop, or an external `docker kill` apart once the owner is gone. The plan says "use exact HLD enums". The HLD names no `unknown` terminal cause.
- **Smallest fix:** state that recovery of an owner-less exited container records the engine exit with `exit_source: engine`, the `client-lease-lost` reason, and `terminal_cause: null` (unknown). Without durable intent or owner record, it is never `exited` (natural) or `stopped`. Add this to slice 3's acceptance.

### L7 (minor). The live client's own uncertain-create path

- **References:** plan 201–205.
- **Gap:** the plan does not say what the still-alive owner does after a dispatched `docker create` returns an error or no usable ID. One bounded discovery by planned name, with label and ID verification, and normal cleanup if found, would leave fewer manual abandonments than leaving every such case to recovery. A discovery miss still remains uncertain.
- **Source note:** `create` is dispatched while the deployment lock is held (`live_run_container.go:94`), with only the caller's cancellable context and no deadline. A hung create therefore holds the deployment lock. That is existing behavior, not a regression. The plan should either bound create by the pinned runner's timeout, recorded as uncertain on expiry, or state that it keeps today's behavior.

### L8 (nit). Public duration syntax detail

- Plan 178–181 accepts sums of units ("1d12h"), rejects repeated units and normalizes to seconds.
- The approved HLD allows whole-second durations with `d`, `h`, `m` and `s`. Compound forms are a reasonable reading but are user-visible syntax.
- Existing blueprint durations use Go `time.ParseDuration` (`blueprint/resolve.go:791-795`), which has no `d` unit.
- Document the exact grammar in shipped help (slice 6) and in slice 1's acceptance. This needs no owner decision.

### L9 (nit). Wording

- Plan 48–49 says "Read-only methods accept the existing read lock". There is no shared read lock. `AcquireExistingOperationLock` is exclusive and simply does not create state (`deploy/operation_lock.go:39-45`). Say so, so implementers do not expect concurrency between reads.

## Load-bearing rules checked and found sound

- **Transaction order:**
  - The nine-step order is preserved.
  - History is projected before retirement, including at `limit: 0`.
  - Replays are idempotent and keep the original time.
  - Pruning is a separate write.
  - Retirement never fails open.
  - Rereading live state before terminal writes keeps a stale client from resurrecting a retired owner.
- **Whole-queue predicates (round-3 item R3-6):** they are covered explicitly. `commitLiveRunQueuePathV1` (`live_run_queue_file.go:756`), `RecoverLiveRunQueueV1`, `commitRemovalQueueLockedV1` (`terminal_removal_guard.go:311-325`) and its callers are all named.
- **Caller receipt file:**
  - Order: preflight, then admitting ownership, then the exclusive durable file, then admission.
  - Ownership is applied before the hard link. The fsowner rule against changing multiply linked files makes this necessary.
  - Windows uses `MoveFileEx` without replace, with write-through.
  - The caller path is never removed, and an unsupported filesystem refuses before launch.
- **Lease handling:**
  - Probes lock and unlock but never unlink.
  - On deferral the lease is closed with its file kept (`QueueEntryLeaseV1.Close`, `control_lease.go:143-150`).
  - Unix uses `flock`, so a probe in another process cannot drop the owner's lock (`operation_lock_unix.go:38-51`).
- **Completion and interrupt:**
  - Completion captures the result without the lock, within a single 30s deadline, and defers without failing.
  - The attach-derived compatibility exit matches `externalCommandExitCode` (`cli/cli.go:1094-1101`).
  - On Ctrl-C, the owner sends the stop before waiting for the lock, within the existing 30s bound (`config.go:276`).
- **Endpoint pinning:** the endpoint stays local (`unix`/`npipe`), as the existing app path already requires through `checkDockerResponsive` (`compose.go:322-331`). There is no regression for remote endpoints.
- **Settings:**
  - No reuse-predicate change; the real stage → build → rebind → install flow is tested.
  - The non-reuse classes are listed.
  - Effective state is `state.Blueprint`.
- **Abandonment:**
  - Abandonment requires the acknowledgement flag, a lost owner and an absent uncertain create at a reachable endpoint.
  - It runs intent, then history, then retirement.
  - Repair does no engine control.
  - Nothing invokes it implicitly.

  L1 also affects the absence check used for abandonment eligibility.
- **Force/drain:** one 30s total, a fair grace share, the final half reserved, per-target commits and refusal on expiry, as the HLD specifies.
- **Native obligations:**
  - Each OS and architecture needs distinct evidence.
  - Optional or skipped Docker smoke is explicitly insufficient.
  - Windows cancellation and Unix abrupt termination are handled separately.
  - Missing evidence stays pending.
- **Slice paths:** every slice path either exists or is clearly new. Dependencies run in order 1 → 2 → 3 → 4 → 5 → 6. Shared files (`live_runs.go`, `cli/runs.go`) are only touched by ordered slices.

## Estimate credibility

The totals of 1,700–2,500 production and 2,750–4,000 test lines remain credible
as forecasts.

| Slice | Production | Assessment |
| --- | --- | --- |
| 2 | 420–600 | Fits the types, validation, history, lease probe and three-file receipt work. L2 adds little; L5 saves about 10–30 lines. |
| 3 | 450–630 | The tightest slice. L1, L6 and L7 add about 40–90 lines. It should still fit near the top of its range. |
| 4 | 220–330 | Fits. |
| 5 | 490–740 | Fits. |
| 1 | 120–160 | Fits, plus the L4 prune hook if assigned here. |

Expect the result toward the upper half of the totals, not over them. These
figures are forecasts, not measurements.

## Owner decisions

None required. L1 to L9 are author revisions that apply the approved HLD and
requirements: verified absence only on positive evidence, existing canonical
conventions, the approved `run-abandon-v1` schema, and HLD-listed prune and LLD
items. Prior owner decisions are unchanged, and abandonment is not widened.

## Evidence limits

- The evidence is static reading at baseline `e84d2fa35acf`. Line numbers refer
  to that checkout.
- I observed no daemon identity behavior, filesystem link or move semantics,
  lock behavior on native hosts, or engine timing.
- All findings are plan or design findings. No implementation or runtime
  behavior is established.
