# Successor review, round 3: ordinary app-run recovery design

**Verdict: revise (narrow).** No blocker. One major contract gap and several
minor accuracy or completeness gaps remain. None reopens an owner decision.
One possible owner question is optional (R3-5).

## Reviewer identity and limits

- Role: successor reviewer. The owner explicitly authorized this review because
  the retained Opus reviewer could not be restarted. This is **not** retained
  conversation continuity and **not** a fresh blind pass. I read the prior
  reports, decisions and correction records. Prior reviews and spent rounds stand.
- Model metadata available to me: `claude-opus-5-5` (Opus 5.5), from the session
  environment. The session exposes a reasoning-effort parameter value of 15, with
  no documented named level. I record only what the metadata shows, not the
  requested settings.
- Method: read-only static review of documents and Go source at the checkout
  baseline (`sl log`: `e84d2fa35acf`). No containers, credentials, installation,
  deployment, runtime probes or subagents. I edited no source, requirements, HLD,
  plan, sidecar or earlier report. This file is my only write.
- This is a design review. It does not approve the whole HLD, approve
  implementation, issue an implementation plan or slices, or show runtime
  behavior. Every "design fix" below is an unimplemented contract statement.

## Exact targets (verified before and after this review)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `requirements.md` | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` | `2c18f7bb55a53396bd06388555871cea0f2d020abceb03f40c426876787b1d20` |
| `engineering-plan.md` | `84b55e441df470dc449af035ded4669bca176078b877f92c6f8b9be5f02e3cf2` |

Also read: `supporting/high-level-design/` `opus-review-round-1.md`,
`opus-followup-round-2.md`, `opus-owner-decisions.md`,
`opus-correction-record.md`, `identity-decision.md`, `opus-round3-brief.md`
(never delivered; its "no replacement" line is superseded by the owner's
authorization); `supporting/requirements/approval-record.md` and
`approved-amendment-20261210.md`. The existing `.review/requirements.md` sidecar
attests the old requirements bytes. It is stale, and I did not use it as current
evidence.

## Human summary

- All owner decisions are carried faithfully: auto IDs plus `--run-id-file`
  (1), reap on the next mutating operation (1a), no `--rm` with result capture
  (3b), explicit exact-run abandonment, and settings reuse through the existing
  rebind with a changed generation.
- R2-3 through R2-8 are resolved as design fixes. R2-1 and R2-2 are resolved by
  owner decision.
- **Major (R3-1):** the new 30s normal-completion budget includes reacquiring
  the operation lock. `reploy build` holds that lock for its whole run. So a
  workload that succeeds while a build is running can be reported as a Reploy
  failure. That contradicts requirement 4 (keep native exit meaning). The fix is
  one paragraph.
- **Accuracy (R3-2):** the settings-reuse mechanism rests on a wrong premise. The
  existing `CurrentBuildMatches` comparison already sees the new desired
  blueprint on both sides. Existing reuse and rebind work with no predicate
  change. Some deployment classes never reach current-build reuse, so they will
  always rebuild. Group 1 shrinks.
- **Other minor items:**
  - Interactive shell shares the create and cleanup path that is being changed.
  - Abandon exit-code text claims a proof it cannot make.
  - Recovery's handling of a pending abandon intent is not defined.
  - Queue-file helpers list the ownership arrays one by one.
  - A permanently unreachable pinned endpoint blocks teardown.
  - Control force and drain have no defined budget.
- Sizing (1,700–2,500 production / 2,750–4,000 test) is credible. Group 1 is
  probably high, and group 3 is tight.

## Original findings: final-context dispositions

"Design fix" means the contract now states feasible behavior (not implemented).
"Representation fix" means the documents stop overclaiming but the underlying
limitation remains. "Management-state change" means the owner-approved exception
changes what Reploy tracks, not resource truth.

| ID | Disposition | Evidence and notes |
| --- | --- | --- |
| M1 | Design fix (owner 1a) | HLD 121–131 keeps reaping with exact endpoint/ID/label checks and reports intervention. Source still removes by name only (`live_run_recovery.go:60-90`, `recoverLiveRunQueuePathV1` in `deploy/live_run_queue_file.go:505-545`). Group 3 owns the rewrite. Budget follow-up in R3-1. |
| M2 | Design fix | HLD 161–168. `queueEntryLeaseAbandonedV1` (`deploy/control_lease.go:175-210`) still unlinks the lease file. Plan group 2 and `control_lease.go` note require a separate non-mutating probe. |
| M3 | Resolved by owner decision (amendment 2); mechanism inaccurate | See R3-2. Old-byte preservation through `Settings *EnvironmentSettings` `omitempty` matches the existing `IdentityMapping` pattern (`blueprint/model.go:48`) and the canonical re-encode check (`blueprint/resolved_document_v1.go:69-75`). |
| M4 | Design fix | Live ownership stays in `live-runs.json`. History is a terminal projection. Crash order is stated (HLD 240–247, plan 30–68). Force/drain, cancel, generation-change and removal sites are listed. Gaps remain in R3-3 (shell) and R3-6 (array predicates). |
| M5 | Design fix | Admitting ownership comes before the caller file. Every pre-create exit settles `started:no` with a reason (HLD 66–78). Coverage counters are descriptive only. |
| M6 | Design fix | Overall budget includes the lock wait. The snapshot is taken under the lock, and engine reads happen after unlock (HLD 170–184). `AcquireExistingOperationLock` exists (`deploy/operation_lock.go:43`) and opens files `O_RDWR`. The HLD states this. |
| M7 | Design fix (owner 3b) | HLD 103–107 and 136–142. `--rm` is set in the shared `transientContainerCommandSpecV1` (`command_execution.go:219`). Scoping problem in R3-3. Completion-budget problem in R3-1. |
| m1 | Management-state change (owner amendment). Resource truth: representation only | Absent uncertain create stays protected until explicit acknowledged abandonment (HLD 144–152, 375–423). Delayed creation stays possible and is disclosed. See R3-4 and R3-9. |
| m2 | Design fix | Legacy path labelled `legacy-unverified`. Modern malformed records cannot enter it (HLD 273–280). |
| m3 | Design fix in intent; incomplete | Authority and history scope are stated (HLD 267–271). The shared execution helpers are not scoped by kind. See R3-3. |
| m4 | Representation fix | `limit` ≤ 1000, 8 KiB proposed record bound, 256 protected. Still unmeasured, which the documents state. |
| m5 | Design fix | HLD 80–91. Publication of the caller file under the operation lock can stall the deployment on stalled caller storage. This is disclosed and accepted. |
| m6 | Design fix | Stop, list and abandon schemas, columns and exit codes are defined. Overall timeout is separate from `--docker-timeout`. |
| m7 | Representation fix | macOS Docker is optional and Windows skips Docker (`.github/workflows/ci.yml:224-247`, confirmed). Nit R3-10 covers linux-arm64. |
| m8 | Design fix | Overlap list is complete for the cited areas. |
| Nits | Design fix | Probabilistic ID uniqueness, unknown exit on absence, and status supersession are all handled. |

## Round-2 findings: final-context dispositions

| ID | Disposition | Notes |
| --- | --- | --- |
| R2-1 | Resolved by owner decision; management-state change, not a truth fix | Requirements amendment (requirements 144–161) and HLD 375–423 define the eligibility, acknowledgement, the order intent → terminal record → retirement, and idempotency. They also cover capacity and teardown release, no implicit force/pressure/reboot path, shared bounded history, and `cleanup_verified:false`. Boot-session change is correctly *not* promoted to settlement proof (HLD 418–419). Session IDs on macOS and Windows come from host boot time (`deploy/boot_session_*.go`). A restart of Docker Desktop or a VM does not change them. Sub-gaps: R3-4 and R3-7. |
| R2-2 | Resolved by owner decision; mechanism premise inaccurate | One full-content `BlueprintDigest`, no second role, and rebind with a changed generation are correctly chosen. My round-2 predecessor proposed relaxing the `CurrentBuildMatches` equality check. That proposal, carried into HLD 301–308 and plan 118–124, does not match the production call flow. See R3-2. |
| R2-3 | Design fix | History is terminal-only. Active and admitting facts come from live ownership (HLD 34–38, plan step 2). |
| R2-4 | Design fix | `settled_at` and `abandoned_at` use the same monotonic effective clock (HLD 333–338). |
| R2-5 | Design fix, with a regression introduced | Admission recovery keeps the 2s budget with deferral and possible forced termination (HLD 128–131; `liveRunRecoveryCleanupTimeoutV1`, `live_run_recovery.go:19`). Completion now has a 30s budget that includes lock reacquisition. That creates R3-1. |
| R2-6 | Design fix | Group 3 owns `config.go` interrupt and attach-error capture before removal (HLD 136–138). Source confirms both the stop-by-name and the forced removal happen before any inspection (`config.go:211-240,264-283`). |
| R2-7 | Design fix | An under-lock non-mutating probe drives the `orphaned` STATUS in every format (HLD 166–168, 216–218). |
| R2-8 | Design fix | The waiting-queue cap is explicit and marked as a compatibility change for whole-HLD approval (HLD 323–326). |

## New findings

### R3-1 (major; whole-HLD contract choice, no owner requirements decision). Completion budget turns lock contention into a Reploy failure

- **References:**
  - HLD 116–119: "30s budget … including lock reacquisition".
  - HLD 105–107: "failure of Reploy cleanup remains a Reploy error".
  - Requirement 4: preserve native exit meaning.
  - Plan group 3 completion check.
- **Source facts:**
  - `RunProviderBuildV1` holds the deployment operation lock for the whole build (`provider_build_run.go:155-163`). Build does not go through control admission.
  - An app run releases the lock during attached execution (`live_run_container.go:102`).
  - Today the run then reacquires the lock with no time limit (`completeAdmittedTransientRunV1`, `live_run_container.go:282`, `context.WithoutCancel`). Because the container was already removed by `--rm`, today's run returns the workload result after any lock wait.
- **Scenario:**
  1. An agent run is in progress.
  2. A developer runs `reploy build` (or `reploy up` with automatic build). It takes 3 minutes.
  3. The workload exits 0 after 1 minute.
  4. Completion cannot get the lock within 30s. The budget expires, and the invocation reports a Reploy cleanup error instead of the workload's exit 0.
  5. The exited container and durable ownership stay until recovery.

  This is new behavior. It is caused by contention, not by a cleanup fault. A long `runs stop` of another run can cause the same result.
- **Smallest fix:** pick one rule in the HLD.
  - (a) Exclude the lock wait from the 30s budget. Keep the existing cancellable lock wait, and bound only the engine calls and publication done under the lock.
  - (b) Capture `.State.ExitCode` from the exact ID without the lock. Ownership is already durable, and the inspect is read-only. Then try lock, persist, remove and verify within the budget. If that budget expires, leave the exited container and ownership for recovery. Return the engine-observed workload result with a "cleanup deferred" warning, not a Reploy failure.

  Either way, do not remove the container before its facts are durable.
- **Classification:** design defect in the representation of an accepted requirement. Runtime truth is not yet established either way.

### R3-2 (minor; simplification and disclosure, no owner decision). Settings reuse needs no `CurrentBuildMatches` change; some classes always rebuild

- **References:** HLD 301–317; plan 118–125; plan group 1.
- **Source facts:**
  - `reploy stage` writes the new desired blueprint into `state.Blueprint` and keeps `Current` (`deploy/desired_state.go:189-223`). Stage never builds (`desired_state_stage.go:29`).
  - In `PrepareLockedProviderBuildV1`, both `loaded.Document` (`build_request_load.go:51,99`) and `current.State` (`current_build.go:84`) come from that same state file under the same lock.
  - So `blueprintPayload != current.State.Blueprint` (`current_build_reuse.go:49`) compares the new document with itself in production. Reuse is decided by the derived checks (request, overlay, runtime policy, verifier, account, base). A typed `Settings` field reaches none of them unless the code adds it. `rebindCurrentBuildLockV1` (`current_build_reuse.go:204-253`) already writes the new full-content digest.
- **Consequences:**
  1. The planned "compare with Settings cleared" change is dead code at best. The real work is to keep `Settings` out of the request, runtime-policy and verifier derivations, and to test stage → build → reuse → rebind.
  2. Existing restrictions mean these classes never reach current-build reuse, so a settings-only change on them rebuilds:
     - deployments with an identity policy: `validateCurrentBuild` returns `errIdentityPolicyBlueprintMismatchV1` after any restage (`current_build.go:110`, `provider_build_prepare.go:285-291`);
     - deployments with application tools (`provider_build_prepare.go:295-296,310`);
     - source-builder or Python-binding tool locks (`provider_build_prepare.go:339-347`);
     - a missing provider cache or base image.

     The HLD names three of these classes generally. It omits application tools.
  3. A settings change takes effect in `state.Blueprint` at stage time. Until a build rebinds the lock, `reploy app` refuses with "stale" (`runtime_readiness.go:156-163`). Installed deployments receive settings only through install from staging (`provider_build_prepare.go:207-208`).
- **Smallest fix:**
  - Replace HLD 301–303 with "no reuse-predicate change; Settings must not feed derived build inputs".
  - List the existing classes that never reuse, including application tools, in the HLD and in acceptance.
  - State that effective retention settings are read from `state.Blueprint`.
  - Shrink group 1.
- **Owner awareness:** if the main consumer's deployments use application tools or an identity policy, they get no image reuse from amendment 2. This is information, not a decision. The requirement already says separate restrictions still apply.

### R3-3 (minor). Interactive shell shares the execution path being changed

- **Source:**
  - `current_shell_run.go:61,65` uses `PlanTransientContainerExecutionV1` (`create … --rm`, `command_execution.go:186-219`) and `RunAdmittedTransientContainerV1`.
  - It also uses the same `config.go` cleanup hook.
  - My predecessor's M7 note ("shell keeps `run --rm` through `TransientCommandSpec`") does not match the current shell path.
- **Scenario:** an implementation drops `--rm` in the shared spec, or adds capture-before-removal in `runTemporaryContainerCommandWithCleanupHookV1`. Shell containers then lose auto-removal, or get app labels and app lifecycle. That conflicts with HLD 267–271.
- **Fix:** state that the removal of `--rm`, the labels, ID capture and result capture apply only to `LiveRunKindAppV1`, with an explicit kind parameter in the shared helpers. Add `current_shell_run.go` to group 3 and add a shell regression test. Size impact is small.

### R3-4 (minor; representation error). Abandon exit-code text makes a false proof claim

- **Reference:** HLD 410–411, which says exit 1 includes "unavailable history, which proves no retirement".
- **Scenario:**
  1. `runs abandon` commits, so retirement is committed. The `abandoned-unverified` record is then evicted. With `limit: 0` it can be evicted in the same prune (HLD 292–293, 329–335).
  2. The caller lost the first response and retries.
  3. The retry gets `found:false`, and the documented meaning says retirement did not happen. That is false. The idempotency promise "confirmed prior abandoned record" holds only within retention.
- **Fix:**
  - Say that unavailable history proves neither retirement nor its absence.
  - Return the history-coverage metadata (`oldest_retained_at`, `evicted_count`) as inspect does.
  - Keep exit 1 if desired. Note the asymmetry with `runs stop`, which exits 0 on unavailable.

### R3-5 (minor; optional owner question). A permanently unreachable pinned endpoint blocks teardown

- **References:**
  - HLD 341–347: "Other unresolved owners still block removal".
  - HLD 384–387: abandonment needs a successful engine check; engine failure refuses.
  - Requirement amendment: abandonment covers absent uncertain create only.
- **Scenario:**
  1. A modern run's container was created on a pinned endpoint, for example a Colima, OrbStack or rootless socket.
  2. That engine is later removed, so the endpoint is permanently unreachable.
  3. Stop, recovery and abandon all refuse. The record consumes one of 256 slots. Staged removal and uninstall are blocked indefinitely.

  Today, name-only removal against the *current* endpoint "succeeds" falsely. The new design is more truthful but has no Reploy-level exit.
- **Smallest fix:** state the limitation and the manual operator path (restore the endpoint, or delete state outside Reploy).
- **Owner question (optional):** should acknowledged abandonment also cover a known-created record whose pinned endpoint stays unreachable? That would widen the approved exception, so only the owner can decide. I do not recommend widening it in this delivery.

### R3-6 (minor; LLD hazard worth naming in the plan). Queue helpers enumerate the three existing arrays

- **Source:**
  - `commitLiveRunQueuePathV1` deletes the queue file when `Runs`, `ControlledSessions` and `Cleanup` are all empty (`deploy/live_run_queue_file.go:756`).
  - `commitRemovalQueueLockedV1` filters only `Runs` during terminal retirement (`deploy/terminal_removal_guard.go:311-325`).
  - The `retained` lease set uses only `Runs` (`deploy/live_run_queue_file.go:549-552`, noted in round 2).
- **Scenario:** a non-scheduling app-ownership entry outlives its queue row, as in uncertain create or pending publication. The next commit then deletes the whole file, and the ownership is lost silently.
- **Fix:** add "every whole-queue predicate (emptiness, retention filter, lease retention, validation, dedup) includes the app-ownership array" to the group 2 completion check, with a fault test.

### R3-7 (minor). Recovery behavior for a pending abandon intent is undefined

- **References:** HLD 397–400 (repair from retained intent) and HLD 147–148 (recovery captures and removes a later positively identified container). Requirement acceptance: "no engine control during abandonment".
- **Scenario:**
  1. The abandon intent is committed, then the process crashes before retirement.
  2. The delayed container then appears.
  3. The next mutating operation's recovery may stop and remove it as a normal uncertain-create owner. It would also record cleanup facts that contradict `cleanup_state:unknown`.
- **Fix:** state one rule. The simplest is that repair of an abandon intent only publishes and retires, with no engine control. Alternatively, define how observed cleanup evidence is attached without changing the cause.

### R3-8 (minor). Control force/drain budget is undefined

- **References:** HLD 133–135, "within the request budget".
- **Gap:** control operations (`up`, `stop`, `restart`, `install`, `uninstall`, `stage`) have no `--timeout`. `stopActiveLiveRunsForControlV1` (`control_admission_modes.go:240-277`) loops over active runs with the caller context. Verified stop, capture, remove and verify, multiplied by up to 256 owners, needs a stated bound or deferral rule.
- **Fix:** name the per-run or total bound, for example the stop default per run with deferral that leaves ownership retained. Reuse the stop helper.

### R3-9 (minor; representation). Effect on ordinary create failures is unstated

- **References:** HLD 420–422.
- **Gap:** HLD 420–422 leaves the create-failure classifier to the LLD. Docker preflight binding (`live_run_container.go:86-92`) already makes an unreachable engine definitive before dispatch. But deterministic daemon-side create errors without a provable classifier (missing image under `--pull never`, invalid mount) become absent `uncertain-create` records. Each one needs a manual `runs abandon`, including for unflagged calls. Today those are removed by name (`live_run_container.go:94-96,197-239`).
- **Fix:** state this effect on requirement 4 compatibility in the HLD. If the LLD finds no provable classifier, surface it again at whole-HLD approval. Owner decision R2-1 already covers the residue, so this item does not reopen it.

### R3-10 (nits)

- `run-inspect-v1` (HLD 186–189) does not list `managed`, but abandoned records carry `managed:false` (HLD 395). Add it, or state that it is derived from `availability`.
- Inspect of a run without a captured ID should state whether it probes the planned name with labels (read-only) or reports unknown.
- Eviction wording (HLD 329) should name "cleanup `verified-absent` or `not-needed`", so pre-create cancellations are clearly evictable.
- Plan 192 claims real-Docker recovery on linux-arm64. The arm64 target smoke uses `--docker-mode optional` (`ci.yml:228-231`). Only the amd64 Linux CI job starts a pinned daemon. Mark arm64 Docker evidence the same way as macOS.
- A foreign container that collides with the planned name blocks stop and abandon. Document the manual removal path.
- The HLD and plan status lines still say "retained Opus review" and "awaiting follow-up". Update them to reflect the successor review when revised.

## Specific assessments requested

- **Abandon → terminal evidence → retirement:**
  - Order, eligibility and acknowledgement: sound.
  - No fake cleanup: sound (`cleanup_verified:false`, `cleanup_state:unknown`, `settled_at` null).
  - Bounded shared history: sound.
  - No implicit invocation: sound.
  - Gaps: R3-4 (idempotency wording) and R3-7 (repair semantics).
- **Terminal-only history, pressure:** consistent with requirements 67–81 and 131. Protected owners are outside the count, and the 256 cap refuses new admission instead of deleting ownership.
- **Settings digest and reuse:** one full-content digest; identity-policy comparisons intact. The mechanism text needs R3-2.
- **Budgets:**
  - The 2s admission budget is correct. Its multi-call recovery may need durable progress per step to converge on slow Docker Desktop hosts. That is LLD work, and explicit `runs stop` is the escape.
  - List, inspect, stop and abandon budgets are coherent.
  - Completion budget: R3-1. Control force: R3-8.
- **Exact endpoint, ID and labels; uncertain create:** consistent. Name-based discovery happens only during uncertain create, and modern records are never deleted by name. Boot change and CLI 125 or stderr are correctly not treated as definitive.
- **Read-only snapshots and lease probe:** consistent. The probe runs under the snapshot lock, deletes nothing, and makes no engine call under the lock.
- **Control paths:** admission, waiting cancel, generation change, force/drain, stop, recovery, staged removal and provider uninstall are all listed. Shell (R3-3) and the queue predicates (R3-6) are the missing parts.

## Sizing credibility

Six provisional groups, 1,700–2,500 production / 2,750–4,000 test incremental
final nonblank lines, excluding comment-only lines.

- The anchors are verified: `live_runs.go` 194/398, `live_run_container.go`
  301/410, `live_run_recovery.go` 433/707, `cli/runs.go` 161/139.
- Group 1 (180–230 production) is probably high by about 50–80 lines after
  R3-2. Its tests stay similar because the reuse-class acceptance grows.
- Group 3 (390–560) is tight. It must absorb the R3-1 restructuring and the
  R3-3 kind scoping, perhaps 30–60 lines.
- Group 5 (490–740) reasonably covers abandonment plus verified force/drain.
- The totals are credible as engineering estimates. They are not measurements,
  and I do not demand LLD detail here.

## Decisions

- **Real owner decision:** only the optional R3-5 question (widen abandonment
  for permanently unreachable pinned endpoints). Not recommended now.
- **Author/HLD revisions, no owner decision:** R3-1 to R3-4 and R3-6 to R3-10.
  The R3-1 choice and the R3-9 compatibility statement belong in whole-HLD
  approval.
- No owner decision was reopened or resolved by this review.

## Evidence limits

- The evidence is static source reading at the checkout baseline. Line numbers
  refer to that checkout.
- I did not run tests, builds, Docker or native hosts. I did not observe daemon
  timing, delayed-create behavior, filesystem durability, Windows `MoveFileEx`
  semantics or lock contention.
- Every disposition above is a design or representation finding. None is
  runtime truth.
