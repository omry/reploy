# Ordinary app-run recovery: engineering sketch and sizing

Status: revised after successor Opus round3, awaiting its targeted R4 re-check. This is a provisional engineering
sketch and size basis paired with [high-level-design.md](high-level-design.md),
not an approved delivery inventory. Formal implementation-plan.md and slices.json
follow complete HLD approval in the retained design workflow. No implementation,
container execution, credential use, publication or multi-identity rebase.

Baseline: main `e84d2fa35acffe2637db1d5fb113cd4ba7b2ad9e`. Authority is the
[amended approved requirements](requirements.md). HLD choices are recorded in
[supporting/high-level-design/opus-owner-decisions.md](supporting/high-level-design/opus-owner-decisions.md).

## Shared state and crash-prefix ordering

Extend `.reploy/live-runs.json` with ordinary app ownership, without creating a
second resource controller. Use an optional non-scheduling app-ownership array
beside Runs, Cleanup and ControlledSessions, retaining bounded invocation facts
until their terminal projection has been committed. An entry's identity is its
existing run ID; queue membership alone does not prove that its owner/resources
are gone. Cleanup retains the same pinned ownership even after scheduling removal.

`.reploy/run-history.json` contains bounded terminal projections and
coverage counters; active/admitting facts are read from live ownership without
per-phase history copies; live entries never gain independent control authority from it.
Use canonical publication, byte/type/string bounds, regular-file and owner checks
under OperationLock. A field missing from a legacy wire representation remains
missing/default; malformed partial modern ownership is not classified as legacy.
New queue fields can make old binaries refuse; do not promise live downgrade.

Required sequence (every durable prefix has an acceptance case):

1. Validate flags/state/build/admission guard. Check the ID-file target before
   any mutating recovery; refuse any existing target without touching it.
2. Acquire deployment lock and lease, allocate collision-checked ID, write
   non-scheduling app ownership with phase admitting. No history rewrite is needed
   to make this state inspectable.
   Check the protected-invocation count before adding this owner.
3. Publish a complete durable caller ID file exclusively, if requested. A final
   EEXIST race settles this attempt canceled without admitting or starting it.
   Publication errors do not remove the caller path or admit work. An abandoned
   admitting entry is recovered as never-started using its durable phase/lease.
4. Admit to existing scheduling queue, or record admission-conflict/cancellation.
   Waiting keeps its lease and original generation; every exit from await records
   never-started when no create intent was written.
5. Before create, bind/record verified local endpoint, expected labels, planned
   name and phase creating in live ownership. Dispatch `docker create` without --rm, capture
   full ID, then persist created/ID; created is not running.
6. Persist start intent and launch by full ID through the current app runner.
   Preserve TTY, signal forwarding, output mounts and native CLI behavior. A stop
   serialized before a late start must prevent starting a replacement container.
7. On natural exit, read exact engine terminal facts outside the lock, separately
   from attach-client status. The execution owner's own interrupt sends graceful
   stop by exact ID and captures facts without waiting for the deployment lock.
   Then acquire the lock within the same total30s post-execution completion budget,
   persist captured facts/interruption cause and only then remove/verify absence.
   Durable intent before stop applies to other actors (explicit stop, recovery,
   force/drain), not to delaying the execution owner's signal forwarding. Pure
   budget deferral keeps resource/ownership and returns the known engine result,
   or the existing attach-derived CLI compatibility code when engine exit is
   unobserved, with warning and honest null structured workload exit. Engine/
   attach disagreement uses engine and warns. Non-timeout engine removal failure
   remains a Reploy error. Genuine launch/integrity/output errors stay errors.

8. Persist terminal facts in retained live ownership; publish terminal history;
   only then remove queue/cleanup/app-ownership state. Failures leave sufficient
   live state for repair. First terminal cause/fact wins; a late client may fill
   compatible unknown fields, not undo stop or fabricate natural completion.
9. Prune only eligible cleaned or explicitly abandoned terminal projections with
   no remaining live owner; update
   bounded eviction count/time metadata. Never evict unknown creation or pending
   cleanup/publication. Reducing settings does not force deletion of ownership.

No two-file atomicity is assumed. Queue-before-projection crashes are repaired
by mutators from retained live state. Projection-before-final-owner-removal means
inspection still sees unresolved ownership and eviction skips it. Normal reads
merge the snapshot without writing repair. If projection publication repeatedly
fails, admission can refuse; do not drop live evidence to make progress.

## Whole-path integration

All newly owned ordinary app operations use the same endpoint/full-ID/label and
post-removal verification helpers. Required integration sites include:

- current_app_command_run.go, current_shell_run.go and live_run_container.go: all abort-before-create,
  create/start failures, cancellation, client completion and output cleanup paths.
  Add explicit run-kind scoping so new app labels/no--rm/result/deferred-cleanup
  behavior cannot alter the shell path that shares these helpers; test current
  shell invocation and cleanup as a regression.
- live_run_admission.go: cancelLiveRunAdmissionV1, waiting owner loss, generation
  changes and conflict admission. Never leave a caller file pointing to an attempt
  that has no status until eviction.
- live_run_recovery.go and deploy/live_run_queue_file.go: owner loss/prior boot
  moves ownership to existing non-scheduling cleanup, captures exited results,
  terminates running orphans, projects facts and retains failures. No name-only
  removal for modern app records.
- control_admission.go and control_admission_modes.go: force/drain/cancel and
  stopActiveLiveRunsForControlV1 cannot discard live ownership without final
  publication and verified resource settlement. They share ordinary stop logic.
- provider_uninstall_run.go, provider_uninstall_remove_dir.go,
  provider_uninstall_pending_remove.go and staged_deployment_remove.go: preflight
  and terminal reconciliation must account for non-scheduling app ownership,
  cleanup and pending terminal projection. The terminal-removal guard alone does
  not own this check; audit its commitRemovalQueueLockedV1 callers too.
- control_lease.go: reuse/factor non-mutating ownership-check logic; the existing
  abandoned-lease helper removes files and is forbidden in list/inspect. Preserve
  mutating lease recovery for admission/control paths.

Legacy app cleanup uses the explicitly labeled legacy compatibility path with
existing local endpoint resolution. Modern malformed/mismatched state cannot
enter it. Shell/controlled sessions keep existing control authority and appear
in current list; ordinary-app history and labels do not silently absorb them.
No new session watchdog or mapped-execution activation.

An engine create whose response was lost can remain in flight after client loss.
Repeated absence plus a dead lease is insufficient proof of no later resource.
Retain uncertain-create ownership until a matching resource is observed/removed
or definitive non-dispatch is established. Until the owner/operator explicitly invokes acknowledged abandonment, this
consumes a protected slot. Do not invent timeout-based fake settlement, automatic
forgetting, daemon restart or a new controller to erase uncertainty. The explicit
exception retires management only; resource truth remains unknown.

## Configuration and existing reuse

Add only typed environment.settings.run_history, limit default100 proposed0..1000
and optional age with no default expiry. Normalize explicit defaults/empty groups
to nil. Strict persisted decode accepts old bytes unchanged and rejects corrupt
or unknown values. New state/queue fields can make old binaries refuse; no live
downgrade is promised.

Keep the one full-content BlueprintDigest and current digest semantics. No
CurrentBuildMatches equality-predicate change is needed: after stage, candidate
and current.State.Blueprint already come from the new desired state. Keep typed
Settings out of derived package request, runtime policy and startup verifier;
exercise existing reuse/rebind through stage -> build, not only synthetic matches.

Preserve non-reuse for restaged identity policy, application tools, source-builder
or Python-binding tool locks, and missing provider cache/base. These classes can
rebuild on settings-only updates; do not weaken their checks for this feature.
The owner accepted changed lock/generation on reuse, including waiting retry.
Retention reads new state.Blueprint after stage; app readiness remains stale
until build/rebind. Installed deployment updates use install from staging.
Preserve old default/absent canonical bytes and full provenance.

## Acknowledged abandonment exception

Group5 owns the exact ordinary-run abandon command, explicit flag, eligibility
checks, intent/history/retirement ordering, coverage of interrupted publication,
capacity release, teardown interaction and distinct read/list status. A committed
abandon-intent repairs only publication/retirement, even if a resource later
appears; never dispatch engine control from that repair. No generic
force alias or automatic caller-policy action. This changes management truth, not
resource truth: managed becomes false while cleanup remains unverified.

Retain modern ownership until acknowledged intent and terminal history publication
are durable. On failure keep the slot and exact ownership so recovery can finish
retirement. Abandoned-unverified terminal records join the same bounded history
limit/age with abandoned_at, never a fake settled_at or new audit store. They are
not successful work or verified cleanup. Native tests inject a delayed daemon
create after abandonment to prove that the result still makes no false promise.
The accepted exception is documented in the amended governing requirements.

## Candidate work groups and line ranges

These are candidate groups, not issued slice IDs or an admitted delivery plan.
Count incremental final delivered nonblank physical lines, excluding
comment-only lines; include docstrings/multiline statements physically, not
added-plus-removed editing churn.
Production includes product code and shipped user documentation/help/packaging;
tests include test helpers and integration drivers. Exclude these design/review
documents, static fixtures, generated files, dependencies and disposable probes.
Shared foundations/tests are counted once in their owner group.

| Group | Change, prerequisite and completion check | Production | Tests |
| --- | --- | --- | --- |
| 1 | Typed history settings and reuse/rebind. Own blueprint model/syntax/resolve/resolved-wire additions and existing stage/build/rebind acceptance; no reuse-predicate code change. Complete when old no-settings fixtures retain bytes/digests, full provenance changes with settings, an eligible settings-only stage -> build reuses the image and install transfers it, and default/null/age validation works. | 120–160 | 240–340 |
| 2 | Durable app ownership/history and caller ID publication. Own deploy/live_run_queue*.go, run_history store, lease probe and portable exclusive-file helper. Depends on group1 settings. Complete when every publication prefix survives fault injection, read probes change no files, caller file remains readable with correct ownership, and retention/256 protected-slot pressure never deletes ownership. Include waiting queue entries in the proposed cap and qualify this explicit --wait behavior change. Every whole-queue emptiness/removal, lease-retention, validation and dedup predicate must include the new app-ownership array, with a fault test preserving ownership after scheduling-row removal. | 420–600 | 590–830 |
| 3 | Existing app execution and automatic recovery. Own command_execution.go, current_app_command_run.go, current_shell_run.go, live_run_container.go, live_run_admission.go, config.go, live_run_recovery.go and the current-shell regression test. Depends on group2. Complete when create/start intent and result capture, including config.go interrupt/attach-error stop and cleanup-hook paths, precede destructive cleanup; no --rm remains on modern ordinary app containers, lost-owner recovery uses its existing total2s budget with deferral/possible forced termination, normal completion captures exact engine exit before lock wait and defers cleanup without changing that result if its total30s budget expires, the execution owner's interrupt never waits for build-lock acquisition before sending stop, shell --rm/cleanup remains compatible, and competing client/stop writers retain correct facts. | 450–630 | 600–870 |
| 4 | Read-only inspect/list and their CLI schemas. Own read operations in cli/runs.go and dockerdeploy/live_runs.go/new observation helper; group2 probe reused. Depends on group3 lifecycle facts. Complete when every format is non-mutating, lock wait shares the budget, engine probes occur outside the lock, lease probes stay under the snapshot lock, plain-text dead owners show orphaned, and stale snapshots stay honest. | 220–330 | 350–510 |
| 5 | Bounded verified stop, acknowledged abandon, control paths and teardown. Own shared ordinary stop helper, control_admission*.go, uninstall/removal integration and CLI stop result/help. Depends on groups3–4. Complete when target stop/retry, force/drain, pre-create cancel, legacy refusal/compatibility and teardown cannot discard modern pending ownership except the explicitly acknowledged eligible abandon action; unknown cleanup stays unknown and terminal facts cannot be overwritten; final publication fits the same budget; force/drain resource settlement shares a total30s budget across all targets after any explicit workload wait, with fair divided grace, time reserved for forced cleanup/publication, per-target committed progress, retained ownership and refused destructive advance on expiry. | 490–740 | 600–850 |
| 6 | Cross-path/native qualification and shipped docs. Own Docker integration drivers and platform qualification additions, final README/reference/Changie work counted only here if not owned above. Depends on groups1–5. Complete when integrated caller loss → inspect → stop → new invocation plus settings and teardown journeys pass on the required hosts, with unavailable host evidence explicitly pending. | 0–40 | 370–600 |
| **Total** | **Six candidate groups; foundations counted once** | **1,700–2,500** | **2,750–4,000** |

Basis: current live_runs.go194 / tests398, live_run_container.go301 / tests410,
live_run_recovery.go433 / tests707, cli/runs.go161 / tests139. These anchors show
the existing style and test surface, not an assertion that touching one file
requires rewriting it all. Opus identified missing paths that invalidate the
former 1,200–1,800 / 2,030–3,120 estimate. Opus round3 found these totals credible. Group1 is now120–160 production after
removing the unnecessary reuse-predicate change, and group3 is450–630 to absorb
lock-free exit capture/deferred completion and app-only shared-helper scoping.
Totals remain1700–2500 production /2750–4000 tests. These are engineering
estimates awaiting follow-up, not measured code or a fixed scope cap.

## Qualification, uncertainty and boundaries

Tests must cover normal/nonzero native exits; create success versus start success;
lost caller receipt; file race/failure before admission; canceled/conflicting
queue admission; waiting generation change; client SIGKILL while running and
after exit; delayed daemon create after an initial absent probe; exact-ID/label
mismatch; unreachable or changed engine; deferred removal; every two-file write
prefix; natural exit versus stop precedence; successful engine exit during build-lock
contention longer than30s with deferred cleanup and preserved native code;
Ctrl-C while a build holds the lock; shared-shell --rm/cleanup regression;
unobserved-engine exit retaining the attach-derived CLI code with warning;
engine/attach disagreement; non-timeout removal failure retaining Reploy error;
multiple force/drain targets sharing grace and resuming from committed progress; ordinary missing-image/invalid-mount create
failures requiring explicit abandonment when rejection cannot be proven; count0/default100/age and clock
rollback with settled_at assigned from the same effective retention clock; 256 protected-record pressure; settings-only reuse and full provenance;
all list formats leaving files untouched; teardown retaining unresolved state unless explicitly abandoned, and refusal/
intent/publication/retirement/race tests for exact-run abandoned-unverified state.
No test assumes client exit proves container exit or queue removal proves cleanup.

Native Linux amd64: ordinary unit/fault tests and pinned-daemon Docker
interruption/recovery. Linux arm64 target smoke is Docker optional; native Docker
recovery evidence requires a Docker-enabled arm64 host and is not proven by CI
smoke success alone. Native macOS amd64/arm64: filesystem/locking tests plus Docker-enabled
host recovery qualification; existing CI smoke uses Docker optional and is not
live-engine proof. Native Windows amd64/arm64: Windows locking/MoveFileEx and
publication tests plus Docker Desktop host qualification; existing CI smoke skips
Docker. Use existing CI/qualification mechanisms; no new backend claim. Native
host evidence can remain pending, but cannot be reported as passing.

Main sizing uncertainties are existing reuse/rebind integration, precise optional
queue wire evolution, endpoint/daemon identity proof, file durability on supported
hosts, and all destructive control paths using shared verified cleanup. LLD must
settle these before claiming implementation readiness. Source reading is the
current evidence; no runtime, credential or container probe has been performed.

The blocked multi-identity campaign remains untouched. Later rebase overlaps:
current_app_command_run.go, command_execution.go, live_run_container.go,
live_run_recovery.go, live_runs.go, live_run_admission.go, control_admission.go,
control_admission_modes.go, live_run_mapped.go, mapped_entry_adapter.go;
deploy/live_run_queue*.go and control_lease.go; blueprint model/syntax/resolve/
resolved_document_v1 and build digest consumers; CLI app/runs; provider and staged
removal. Preserve unmapped/mapped admission, generation and identity-policy digest
roles, extended optional queue bytes, endpoint/labels and output semantics. First
recover the campaign's blocked candidate operation via its supported workflow;
this design does not authorize recovery, restack or activation.

## Readiness and gates

The owner approved both round2 decisions: a narrow acknowledged uncertain-create
abandonment exception and existing image reuse/rebind with changed generation.
All other requirements/identity boundaries are preserved. Round2 engineering
corrections include terminal-only history, one retention clock for timestamps/
age, bounded admission/completion cleanup, config.go capture-before-removal,
orphaned text status and explicit waiting-queue capacity behavior.

The amended requirements and these revised documents need affected review. Prior
requirements stamps bind the old bytes and are not claimed current. Whole-HLD
approval and the later canonical implementation-plan/slices inventory still have
their original gates. No task or workflow allowance is reset by these corrections.
