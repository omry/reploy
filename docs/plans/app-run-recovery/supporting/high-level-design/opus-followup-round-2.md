# Opus follow-up review, round 2

Reviewer: Opus 5.5, same review conversation as
[opus-review-round-1.md](opus-review-round-1.md). Read-only design review. No
product source, design or plan file was changed. No containers, credentials or
runtime probes were used.

Reviewed bytes (verified before and after this review):

| File | SHA256 |
| --- | --- |
| `high-level-design.md` | `665be6a27fb41125911116abde43dde6327290aaedf7152042a78124714c9911` |
| `engineering-plan.md` | `f8b852316898618d2c83658a5e1efd196cd1f350d66293a4d2bf0267d5d2bac7` |
| `requirements.md` (unchanged) | `92d26ff8010f4cce0927fe7753e4b31d0ea2720daa855a77effbc96058c3d817` |

Also read: `supporting/high-level-design/opus-owner-decisions.md`,
`supporting/high-level-design/opus-correction-record.md`, and the cited source
under `internal/` at the inspected baseline.

## Human summary

**Verdict: revise (narrow).** Most round-1 findings are closed as design
(representation) fixes. All three owner decisions (1a, 2a, 3b) are reflected
correctly. No round-1 finding has regressed into a worse contract. Three problems
remain that should be settled before whole-HLD approval:

1. **R2-1 (major, decision needed): the unresolved-create limitation is not
   bounded.** As written, one absent `uncertain-create` record stays protected
   forever. It permanently uses one of 256 slots and, by the teardown rule, blocks
   staged removal and uninstall of that deployment. Because a docker CLI create
   failure cannot always be classified, this can happen on ordinary create errors,
   not only on a hard client crash. The design needs at least one bounded exit:
   a host boot-session change as definitive proof (an existing primitive), plus
   an owner decision on an explicit, honestly labelled operator abandonment or
   teardown override.
2. **R2-2 (major, decision/clarification needed): the build-only digest role is
   ambiguous, and the chosen mechanism is more complex than the code needs.**
   `BuildLockV1.BlueprintDigest` is one field. The HLD keeps a full-content digest
   for provenance and also introduces a build-only projection for readiness,
   publication and reuse. It does not say which value the lock stores. Identity
   policy code compares `DocumentDigestV1` (full content) against that same field.
   The existing `rebindCurrentBuildLockV1` path already reuses an image under a new
   full-content lock digest. Relaxing only the `CurrentBuildMatches` equality check
   to compare Settings-cleared documents gives owner choice 2a without a second
   digest role. Confirm which reading of "build identity" the owner meant.
3. **R2-3 (minor, simplification): history mirrors every active phase.** The
   live ownership entry is authoritative and readers already merge it. Mirroring
   admitting/creating/created/starting into `run-history.json` multiplies
   crash prefixes, fsync'd rewrites and the "history write failure prevents
   dispatch" coupling. Terminal-only projection would remove work and risk.

Sizing: the six groups and 1,600–2,400 production / 2,600–3,800 test lines are
**credible if R2-2 and R2-3 take the simpler route**. If they keep the projection
digest and per-phase mirroring, expect the top of both ranges or slightly above.

Everything here is design review. No runtime truth is established. Native
Docker behavior on macOS and Windows remains unproven, as the documents now say.

## Round-1 finding dispositions

Classification: **design fix** = the contract now states a correct, feasible
behavior (still unimplemented). **Representation fix** = the documents stop
overclaiming, but the underlying limitation remains. **Open** = a remaining
problem is described below.

| ID | Round-1 issue | Status | Notes |
| --- | --- | --- | --- |
| M1 | Orphan reaped by unrelated commands | Design fix (owner 1a) | HLD lines 115–121 state reaping on the next mutating operation, verified checks, `client-lease-lost`, intervention reported. Matches recovery call sites (`live_run_admission.go:99,134`, `control_admission.go:96,131`, `control_admission_modes.go:123`, `live_runs.go:119`). Open sub-point: the admission recovery budget, see R2-5. |
| M2 | Lease probe mutates; list inconsistency | Design fix | All list formats are read-only (HLD 148–154). Forbids `queueEntryLeaseAbandonedV1` (`control_lease.go:175-210`, which unlinks). Removing list-triggered recovery is a deliberate, documented behavior change. Small gap in R2-7. |
| M3 | Settings change invalidates build | Design fix in intent (owner 2a); **open** on mechanism | See R2-2. |
| M4 | Two ownership files; uncovered paths | Design fix | Live ownership stays in `live-runs.json` as a non-scheduling array, mirroring `ControlledSessionOwnershipV1`. Crash-prefix order and first-terminal-fact-wins are stated. Force/drain (`stopActiveLiveRunsForControlV1`, `control_admission_modes.go:240-277`), cancel/generation paths and the real removal files (`provider_uninstall_run.go`, `provider_uninstall_remove_dir.go`, `provider_uninstall_pending_remove.go`, `staged_deployment_remove.go`) are now listed. The removal file names were verified in source. Simplification in R2-3. |
| M5 | ID-file crash windows | Design fix | Admitting ownership and projection precede the caller file; every pre-create exit settles `started:no` with a reason; the final EEXIST race settles canceled. `oldest_retained_at`/`evicted_count` are explicitly descriptive only. `limit: 0` remains allowed and honestly ambiguous. Acceptable. |
| M6 | Inspect unbounded; stalls deployment | Design fix | The overall budget includes the lock wait; engine reads happen after unlock. Permission/missing-state errors are explicit. The normal-completion budget is still unstated, see R2-5. |
| M7 | Exit code unreliable; `--rm` | Design fix (owner 3b) | `--rm` dropped for modern ordinary app containers only (shell keeps `run --rm` through `TransientCommandSpec`). `ExitCode`/`FinishedAt` captured before removal; the attach exit is separate. Required change noted in R2-6: `stopNativeCommandContainerV1` (`config.go:271-283`) and the cleanup hook currently run `rm --force` and would destroy the evidence. Group 3 owns `config.go`, so this is in scope. |
| m1 | Uncertain-create absence | **Representation fix only; open** | The documents now stop claiming false settlement. The underlying limitation is now unbounded. See R2-1. |
| m2 | Legacy records without labels/endpoint | Design fix | Legacy path uses existing local endpoint resolution, reports `assurance:legacy-unverified`, and modern malformed records cannot enter it. Honest weak guarantee. |
| m3 | Shell/controlled sessions | Design fix | Existing authority kept; no manufactured app history; the stop budget applies. |
| m4 | Single-file size | Representation fix | `limit` ≤ 1000, 8 KiB proposed bound, 256 protected. Still unmeasured, which is stated. Write amplification grows with per-phase mirroring, see R2-3. |
| m5 | ID-file details | Design fix | fsowner, no partial-file fallback, fixed-prefix temp names, caller storage responsibility. |
| m6 | Contract gaps | Design fix | `run-stop-v1`, list columns, overall vs preflight timeout, in-budget final publication allowance. |
| m7 | macOS Docker unproven | Representation fix | Both macOS optional-Docker and Windows skipped-Docker limits stated. Native evidence still pending. |
| m8 | Overlap list | Design fix | Complete for the cited areas. |
| Nits | Status line, ID reuse, phase on absence | Design fix | Requirements status supersession linked; probabilistic uniqueness stated; missing exit stays unknown. |

## New and remaining findings

### R2-1 (major, decision needed). Unresolved-create retention is unbounded and can block teardown

References: HLD lines 132–139 and 312–316; plan lines 100–106; source
`live_run_container.go:350-353` (create error → `abortAdmittedTransientBeforeStartV1`,
today `rm --force` by name).

Failure mode:

- The HLD keeps an absent `uncertain-create` record protected with no automatic
  settlement and no forget. It also says staged removal and uninstall "must
  reconcile or refuse unresolved ownership". Combined, one such record makes the
  deployment impossible to remove through Reploy, permanently.
- Each record also holds one of 256 protected slots. At 256, new launches refuse.
- The trigger is wider than a hard client crash. A live client that gets a
  `docker create` failure has only the docker CLI exit status (often 125) and
  stderr. A daemon-side rejection and a lost connection or client timeout look
  alike unless stderr is parsed. The HLD treats "definitive rejection before
  dispatch" as the only proof of `not-created`. A cautious implementation will
  therefore classify many ordinary create failures (bad mount, missing image under
  `--pull never`) as uncertain. Today those failures are cleaned up by name.

Concrete fix (pick and record):

1. **Cheap definitive proof (recommended, no new mechanism):** a host
   boot-session change since the create dispatch (`boot_session_*`, already used
   for `prior-boot-session` in `recoverLiveRunQueuePathV1`) proves that the daemon
   request cannot complete later on a verified local endpoint. Settle an absent
   uncertain create as `not-created`/`verified-absent` with reason
   `prior-boot-session`. A verified daemon-restart identity could be added later
   if the LLD finds a portable source. This is sufficient, not necessary, proof.
2. **Classify received daemon errors:** state that a create error response
   received from the daemon is definitive. Only a missing response (killed client,
   connection loss, client timeout) is uncertain. The LLD owns the classification
   rule, but the HLD must not make every create error uncertain.
3. **Owner decision for the residue:** either (a) an explicit operator action that
   moves an uncertain record to `abandoned-unverified`, releases the slot and never
   reports settlement, or (b) a teardown rule that lets staged removal/uninstall
   proceed after explicit acknowledgement, recording that the uncertain resource,
   if it ever appears, is outside Reploy's ownership. Without one of these, the
   limitation is a permanent brick, not a conservative limitation.

Requirements tension: requirement "pending work remains visible and retryable"
is met, but requirement 6 and the bounded-operation intent are not, because the
store and the block are unbounded in time.

### R2-2 (major, decision/clarification needed). Digest role ambiguity; the existing rebind path is simpler

References: HLD lines 285–294; plan lines 116–124; source
`current_build_reuse.go:31-50` (`blueprintPayload != current.State.Blueprint` →
"blueprint changed"), `current_build_reuse.go:204-253` (`rebindCurrentBuildLockV1`
writes a new full-content `BlueprintDigest` onto a reused image),
`provider_build_prepare.go:363`, `identity_policy_lock.go:15-48`
(`DocumentDigestV1(document)` and `ResolvedDocumentDigestV1(payload)` compared to
`lock.BlueprintDigest`), `runtime_readiness.go:193-198`.

Failure mode:

- `BuildLockV1` has one `BlueprintDigest` field. The HLD says to "keep the complete
  resolved document and its full-content digest for state, authorization and
  provenance" and also to "use [the build-input projection] consistently in build
  creation/reuse/readiness/publication". It never says which digest the lock
  stores.
- If the lock stores the projection digest, `validateSelectedIdentityPolicyV1`
  and `validateDocumentIdentityPolicyV1` fail for any document with an identity
  policy and non-default settings, because they compare the full digest. The
  plan acknowledges role risk ("tests must catch mismatched roles"), but this is
  a contract decision, not a test concern.
  `verified_build_report.go:176,241` also publishes this field as an input digest.
- If the lock stores the full digest, readiness and publication cannot switch to
  the projection without a second stored field.

Simpler route that satisfies 2a:

- Keep every existing digest meaning unchanged. Change only the reuse decision
  in `CurrentBuildMatches` to compare the encoded documents with Settings cleared.
  The existing `rebindCurrentBuildLockV1` call (`provider_build_prepare.go:363`)
  then republishes the lock with the new full-content digest on the same image.
  No image rebuild, no second digest role, and identity policy keeps working.
- Cost: a settings-only update yields a new build-lock digest and generation
  pointer. Waiting runs would see `generation-changed`, and any label derived
  from the lock digest changes. The image and provider closure are unchanged.

Decision needed: does owner choice 2a mean "no image rebuild for a settings-only
change" (rebind route satisfies it) or "the build-lock digest itself must not
change" (projection route; then the stored-field role must be specified, and the
identity-policy comparisons redefined)? Record the answer in the HLD.

### R2-3 (minor, simplification). Terminal-only history projection

References: HLD lines 34–38 and 64–67; plan steps 2, 5, 6 and lines 62–66.

The HLD makes live ownership the sole authority and says reads merge live
ownership with history. Mirroring each active phase (admitting, creating,
created, start intent) into `run-history.json` therefore adds no information.
It does add:

- About four extra fsync'd whole-file rewrites per run. With `limit` up to 1000
  plus 256 protected records, each rewrite can be megabytes.
- More two-file crash prefixes to test ("every two-file write prefix" in the plan).
- A launch dependency: "a history write failure prevents dispatch" (plan step 5).

Recommendation: write history only for terminal or unresolved-terminal records
(and repair-from-ownership). Inspect and list already read the live entry.
This is optional, but it is the main lever to keep groups 2–3 inside their ranges.

### R2-4 (minor). Forward clock jumps under the retention ratchet

Reference: HLD lines 307–310.

`max(previous, now)` prevents rollback resurrection. It does not say that
`settled_at` uses the same effective clock. If `settled_at` uses raw wall time
after a forward jump that later corrects, every new record has
`effective_now - settled_at` ≥ the jump and is evicted on its first prune when
`max_age` is set. Fix: define `settled_at` from the same effective clock.

### R2-5 (minor). Budgets for admission recovery and normal completion

References: HLD lines 115–131 and 241–249; source
`live_run_recovery.go:19` (`liveRunRecoveryCleanupTimeoutV1 = 2s`), `config.go:276`
(native stop grace 30 s).

- `reploy app` has no `--timeout`. Under 1a, admission recovery now performs
  inspect, stop, capture, remove and verify for each orphan. State whether the
  existing 2 s recovery budget (with deferral) still applies. If it does, a
  running orphan reaped at admission gets forced termination, not the
  "configured engine stop policy". Say so in the contract.
- Normal completion (plan steps 7–8) runs engine inspect/remove/verify. If this
  happens under the reacquired `OperationLock` with `context.WithoutCancel`, a
  hung engine holds the deployment lock indefinitely. Inspect then times out,
  which is honest but degrades every caller. State a completion bound, or do the
  exact-ID engine work outside the lock (ownership is already durable) and
  reacquire only to publish.
- Stop's 30 s default and the existing 30 s native stop grace overlap. State that
  the graceful phase is truncated to fit the request budget.

### R2-6 (minor). Capture-before-remove must cover the interrupt paths

Reference: source `config.go:211-240,264-283`. Interrupt handling and the cleanup
hook call `rm --force` on the container (through `cleanupSpec`) before Reploy
could inspect it. Choice 3b requires these paths to stop, inspect `State`, then
remove. Group 3 owns `config.go`, so this is covered in scope. Name it in the
group 3 completion check, because it is the easiest place for evidence to be lost.

### R2-7 (minor). Status of plain-text list rows for dead owners

Reference: HLD lines 200–206. With list-triggered recovery removed, a run whose
client died stays in the queue until a mutator runs. The `ID STATUS KIND NAME`
text output would show it as `active` unless the read-only lease probe feeds
STATUS. State that list rows show a distinct status (for example `orphaned`) or
reason. Also state whether the lease probe runs under the snapshot lock. Outside
the lock, a probe briefly holding an abandoned lease can make a concurrent
mutator skip one reap cycle. This is harmless but should be known.

### R2-8 (nit). Protected cap scope

The 256 cap on "protected ordinary invocations" includes waiting entries. That
adds a new queue-depth limit to existing `--wait` behavior. It is probably fine;
state it as a deliberate compatibility change.

## Specific assessments requested

- **Conservative unresolved-create limitation:** honest as representation, but
  not acceptable as final without a bound. See R2-1. Recommended minimum: the
  boot-session proof and the received-error classification, plus an owner
  decision on the residue.
- **Build-only versus full provenance digest roles:** the intent is correct
  (do not weaken `ResolvedDocumentDigestV1`, mapping or policy bindings). The
  single stored lock field makes the two-role design underspecified. The rebind
  route avoids a second role. See R2-2.
- **Two-file crash-prefix ordering:** sound. Ownership first, projection second,
  ownership removal last. Reads merge without repair. Eviction skips entries with
  live ownership. The only concern is unnecessary prefixes from per-phase
  mirroring (R2-3). Admitting-phase ownership must be added to the `retained`
  set passed to `removeOrphanedQueueEntryLeasesV1`
  (`live_run_queue_file.go:575`). Today that set is built from `queue.Runs` only;
  this is an LLD item, not a contract gap.
- **Time budgets:** list/inspect/stop budgets are coherent and correctly separated
  from `--docker-timeout`. Gaps: admission recovery and normal completion (R2-5).
- **Legacy guarantees:** appropriately weak and explicitly labelled. Downgrade
  refusal (old binaries reject the new queue and state fields under
  `DisallowUnknownFields`) is documented with a quiescent restage path. No
  overclaim found.
- **Six groups and line ranges:** order and dependencies are sound. Group 1
  (200–290) fits the rebind route; the projection route with a role audit across
  about ten consumers is likely 300+. Group 3 (390–560) is tight given start-by-ID,
  create-ID capture, interrupt-path capture (R2-6) and the recovery rewrite. If
  R2-2 and R2-3 take the simpler routes, the totals of 1,600–2,400 production and
  2,600–3,800 test remain credible. Otherwise expect the upper end or about 10%
  above it. These are estimates, not measurements.

## Decisions needed from the owner

1. R2-1: accept a host boot-session change as definitive absence proof for an
   uncertain create, and choose either an explicit `abandoned-unverified`
   operator action or an acknowledged teardown override for the residue.
2. R2-2: confirm whether "excluded from build identity" means "no image rebuild"
   (rebind route) or "unchanged build-lock digest" (projection route with a
   specified stored-field role).

R2-3 to R2-8 can be resolved by the author without owner decisions.
