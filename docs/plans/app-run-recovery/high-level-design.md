# Ordinary app-run recovery: high-level design

Status: editorial successor of the owner-approved lifecycle design. The preceding
approved bytes and current wording change are preserved in the
[revision record](../agent-sandbox-plus/supporting/generic-skills-20261210/revision.md).
This copy removes a consumer-specific workflow reference; no lifecycle/API
decision changed. The edited bytes need affected verification before the old
closure can be applied to them. Implementation remains unauthorized.

The owner accepted automatic
IDs with optional `--run-id-file`, reap on the next mutating operation, explicit
container result capture/removal, acknowledged uncertain-create abandonment and
settings-only image reuse with normal generation rebinding. Design only;
no implementation or runtime truth is claimed.

Authority: [requirements.md](requirements.md), amended SHA256
`8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5`. The original approved requirements identity and
the latest explicit amendment approval are retained in the
[approval record](supporting/requirements/approval-record.md).
[Owner decisions](supporting/high-level-design/opus-owner-decisions.md) retain the
review choices. [engineering-plan.md](engineering-plan.md) is the provisional
source/size sketch, not an approved implementation plan.

## Responsibility and existing foundations

One run is one ordinary app invocation, not an environment or agent conversation.
Extend the existing `app` path, deployment `OperationLock`, queue entry lease,
generation guard and live-run cleanup inventory. Reuse portable locks, guarded
state publication and local engine adapters. No new controller, daemon, reaper,
global database or lifecycle service. Callers retain task/session policy and
exports; Reploy supplies invocation identity, observations and exact recovery.

`.reploy/live-runs.json` remains the sole live resource authority. Extend its
ordinary app ownership with a non-scheduling per-invocation entry, analogous to
the existing controlled-session ownership: run/generation/build identity, boot
session, pinned endpoint, planned container name, exact ID when known, phase,
control intent and facts pending publication. Waiting/active queue membership
continues to control scheduling. Cleanup retains the same ownership after queue
removal. It is not copied into a second control registry.

`.reploy/run-history.json` is the bounded terminal projection. Active and
admitting facts come directly from live ownership; do not mirror every phase
into history. History never authorizes control independently of live ownership. The files use existing atomic replacement under the same operation
lock; they are not a fictitious two-file transaction. Keep ownership until the
terminal projection is durable. Recovery repairs an interrupted projection.

## Launch and caller correlation

```text
reploy app [--dir DIR] [--deployed-only] [--wait]
           [--output-dir DIR | --output-file FILE]
           [--run-id-file PATH] COMMAND [ARG ...]
reploy runs list [--dir DIR] [--all] [--format text|json] [--timeout DURATION]
reploy runs inspect RUN_ID [--dir DIR] [--format text|json] [--timeout DURATION]
reploy runs stop RUN_ID [--dir DIR] [--format text|json] [--timeout DURATION]
reploy runs abandon RUN_ID --acknowledge-unverified [--dir DIR]
                    [--format text|json] [--timeout DURATION]
```

Retain current app argument forwarding and separator behavior; no new parsing of
workload arguments. No `reserve` command or caller-selected ID. Auto-allocation
uses existing `run-<16hex>` IDs, checks retained collisions under the lock and
retries a bounded number of times. This is probabilistic uniqueness, not a promise
that a deleted 64-bit identity can never recur.

For a recoverable launch, the caller supplies a fresh per-attempt file path.
Validate flags, deployment/build and mapped-execution guards first. An existing
path (including empty file, directory or symlink) refuses before allocation,
recovery, history writes or engine operations; a final non-replacing publication
also closes the concurrent creation race. Losing that final race can leave only
a canceled metadata attempt, never a new workload. The parent must already exist.

Under the operation lock: acquire a lease; publish non-scheduling `admitting`
ownership; then durably publish `<RUN_ID>\n` to the
caller path without replacing anything. Only after successful file publication
may queue admission and container creation occur. Unflagged ordinary calls use
the same lifecycle/history, with existing stdout/stderr/TTY and exit semantics.
The ID-file path is not retained in history and is never mounted into the agent.

If file publication or admission fails, settle `started:no`, `canceled` with a
bounded reason such as `id-file-publication-failed`, `admission-conflict`,
`generation-changed` or `canceled-before-create`. If the client dies, recovery
uses the lease and durable pre-create phase to settle the unused attempt. A
terminal history projection failure retains its live owner for repair. No caller file is removed on a
launch failure: its existence continues to prevent accidental duplicate launch.

Publication uses a complete synced temporary file in the destination directory,
then a non-replacing atomic publication (hard link on Unix, non-replacing
MoveFileEx on Windows), with appropriate parent-owner transfer through `fsowner`
and directory durability where supported. Unsupported publication semantics fail
before workload start; do not fall back to publishing a partial empty ID file.
Temporary names have a fixed Reploy prefix and random suffix. Delete only this
operation's known temporary path. A hard crash can leave a small temporary file;
that is not an authorized launch or a reason to sweep unrelated files. The caller
must use durable storage and preserve the file for the required retry lifetime.
Deleting/reusing it relinquishes duplicate prevention; no global forever promise.
A hostile caller filesystem or permanently stalled storage is outside the timing
and integrity guarantee. No arbitrary directory creation or network-file claim.

Example: launch with `--run-id-file /state/task-42/attempt-1.runid`. After client
loss, read that file and inspect its ID. Reusing that path refuses, even after
history expiry. To intentionally resume an agent, choose `attempt-2.runid`; that
is another invocation. An absent file means this launch did not pass the durable
correlation gate, provided its storage has not been lost or edited. An unavailable
history response never proves that no work ran. The file is caller-owned retained
evidence, not an engine-control credential or Reploy workspace checkpoint.

## Container execution, terminal evidence and recovery

Ordinary app containers no longer use `--rm` (owner choice 3b). Reploy captures
engine `.State.ExitCode` and `.State.FinishedAt` before explicit removal. An attach
CLI exit is recorded separately and is not proof of the workload's exit. Normal
stream/exit behavior remains compatible. A deferred cleanup budget is separate
from a verified workload result; integrity, launch and output-publication failures
remain Reploy errors. Output publication remains the existing result channel.

Before `docker create`, persist planned name, pinned verified local endpoint,
generation/build and expected `io.reploy.app.{run,environment,generation,build}`
labels in live ownership. Include the labels on create. Capture and persist the
full 64-hex container ID after create; `created` does not mean `started`. Dispatch
start against the exact ID only after durable start intent. On normal completion,
first inspect that exact endpoint/ID/labels without the deployment lock and capture
engine terminal state/exit facts. Then try lock reacquisition, durable terminal
publication, removal and absence verification within a separate total30s completion
budget starting at the end of attached execution. Do not remove before captured
facts have been committed in live ownership. This budget does not limit workload
run time. A build can hold the lock for minutes; if completion cannot acquire it
or finish cleanup in budget, retain the exited container and original durable
ownership, return the verified engine workload exit result with a cleanup-deferred
warning, and let the next mutating operation finish publication/cleanup. Ordinary
budget deferral alone must not turn workload exit0 into a Reploy failure. An
unknown/unverified exit remains unknown, and a mismatched identity or actual
output-publication/integrity failure is not downgraded to this warning path.

When the verified engine exit is unavailable, keep the existing attach-derived
CLI process exit code as a compatibility value and emit a warning. That process
code is not proof of native workload exit: structured exit_code stays null with
exit_source:unobserved, while client_exit_code records the compatibility value.
When verified engine and attach values disagree, use the engine result and warn.
The existing cancellation mapping (including130) and genuine launch/integrity/
output-publication errors remain. A non-timeout engine removal failure remains
a Reploy error as today; only pure completion-budget deferral is a warning.

The execution owner's own Ctrl-C/interrupt sends exact-ID graceful stop and reads
terminal facts without waiting for the deployment lock. It then records its
interruption/result under the same30s completion budget and deferral rule before
removal. Durable control intent before engine effects below applies to other
actors (explicit stop, recovery and force/drain), not to blocking the execution
owner's signal forwarding behind a build. Record the interruption cause when
the owner obtains the lock; if the owner dies first, retained observations must
not invent a durable intervention cause.

Scope dropping --rm, app ownership labels, ID/result capture, and deferred
completion behavior explicitly by LiveRunKindAppV1 in the shared execution/cleanup
helpers. current_shell_run.go also calls these helpers; shell and controlled
session execution keep existing --rm, authority and exit behavior. Qualify that
with a current-shell regression test rather than relying on helper names.

The next mutating operation still recovers a lost-client run (owner choice 1a).
Listing/inspection never trigger this. Recovery records `client-lease-lost`, then
uses the same exact endpoint/ID/label checks as explicit stop.
Here client-lease-lost only proves the previous owner no longer holds its lease;
it includes an owner that returned after cleanup deferral and does not prove a
crash. Persist completion-deferred when a later lock acquisition permits that
more specific observation; otherwise keep the reason's limited meaning. If the container
already exited, capture its result before removal. If it is running, terminate it
and report intervention, not natural task completion. Dropping `--rm` does not
promise that orphaned tasks get to finish. A stopped container can remain until
normal cleanup, explicit stop or the next mutating operation; no background sweep.
Admission recovery keeps the existing 2s total cleanup budget and defers remaining
work when exhausted. This short recovery path may force termination instead of
waiting for normal graceful-stop policy. Explicit stop and interrupt cleanup
truncate graceful waiting to fit their own remaining budgets.

For stop, recovery and control force/drain, persist control intent before engine
side effects. Use configured engine stop policy, then forced removal if necessary,
within the request budget. Capture exit facts after stopping and before removing
when available. Refactor the interrupt/attach-error cleanup hook in `config.go`
to stop, inspect and record before its current forced-removal step. Do not let
that hook destroy exit evidence first. Durable control intent fixes the terminal cause (`stopped` or
`canceled`); a late attach return cannot change it to natural `exited`. The first
verified terminal fact wins; later matching evidence may fill missing fields,
never contradict a recorded ID, exit result or cause. Unknowns can become known;
an absence observation does not erase a previously observed exit code.

If create was dispatched but its result is unknown, a missing name on one or
several inspections does not prove that the daemon cannot still finish create.
A dead lease also does not prove completion of an accepted daemon request. Keep
`uncertain-create` ownership protected while absent. A later positively identified
container can be captured, removed and verified normally. Definitive rejection
before dispatch proves `not-created`. No false settled result or automatic
forget; an absent uncertain create can remain unresolved and consume capacity.
Until explicit abandonment below, this state remains protected. Do not turn an
uncertain external outcome into verified settlement just to release capacity.

Control scope is the owned app container and processes under its engine lifecycle.
Verified removal proves that scope stopped. It does not prove host-wide isolation
or stop work launched through separately granted host/engine services. No stronger
claim is inferred from Docker client exit, missing scheduling entry or timeout.

## Read-only observation and listing

All list formats and inspect are read-only, including plain text. This deliberately
removes the old list command's implicit recovery; mutating commands retain it.
AcquireExistingOperationLock opens existing files without creating state. It
requires current lock-file access (including O_RDWR on existing adapters); this
is not a promise of access for an account with read-only filesystem permissions.
A non-mutating lease probe runs under the snapshot operation lock. It may
briefly acquire/release a lease lock, but must not
unlink a lease, create a file or call the recovery probe that deletes leases.

Read a coherent queue/history snapshot under the lock, then release it before
any engine call. Listing uses metadata only. Inspect may query the recorded exact
endpoint/ID and labels. If no full ID was captured, it may discover by the
persisted planned name at that endpoint and verify labels/full ID read-only;
a mismatch is reported without adopting it, and absence during uncertain create
remains unknown. It never builds, authenticates, repairs, prunes, publishes,
removes or falls back to another endpoint. Report `snapshot_at`, `observed_at`
and separate sources. Engine results are observations of the captured identity;
concurrent completion can make the snapshot old, so do not present a combined
atomic deployment snapshot or infer persisted cleanup success from live absence.

`--timeout` is an overall request budget including lock wait and engine calls:
default 10s for list/inspect, 30s for stop. A positive Go duration is required.
Global `--docker-timeout` remains its existing preflight bound; it does not set
or override this overall budget. If both apply, use the earlier deadline.
No engine call or lock reacquisition receives a fresh full request budget.
Filesystem publication uses existing durability semantics, not hard real-time
preemption of a stalled kernel/filesystem.

`run-inspect-v1` returns: `run_id`, `found`, `availability`, `kind`, `command_name`,
`generation_reference`, `phase`, `started`, `exit_code`, `exit_source`,
`client_exit_code`, `managed`, `terminal_cause`, `process_state`, `container_state`,
`cleanup_state`, `engine_reachable`, observation times and bounded `reason_codes`.

- Availability: `active`, `unresolved`, `settled`, `unavailable`.
- Phase: `admitting`, `waiting`, `creating`, `created`, `starting`, `running`,
  `exited`, `canceled`, `stopped`, `unknown`.
- Started: `yes`, `no`, `unknown`; engine-created state alone is not `yes`.
- Exit code: integer only from verified engine exit state, otherwise null;
  source `engine` or `unobserved`. A stopped run can have an engine code without
  becoming a naturally completed task.
- Process: `not-started`, `running`, `exited`, `absent`, `unknown`.
- Container: `not-created`, `present-created`, `present-running`, `present-exited`,
  `absent`, `mismatch`, `unknown`.
- Cleanup: `not-needed`, `pending`, `verified-absent`, `failed`, `unknown`.
  Live absence alone is not persisted verified cleanup.
- Engine: `yes`, `no`, `not-probed`. Missing deployment/permission/corrupt state
  is an operation error, not an unreachable engine or a missing run.

A missing/evicted ID returns `found:false`, `availability:unavailable`,
`oldest_retained_at` (or null) and a saturating `evicted_count`. These describe
history coverage only; timestamps or the caller file's mtime cannot prove whether
an unavailable run ran. No per-ID tombstones. Stable reasons include
`client-lease-lost`, `prior-boot-session`, `uncertain-create`, `engine-unreachable`,
`engine-timeout`, `ownership-mismatch`, `container-cleanup-failed`,
`exit-unobserved`, `history-publication-pending` and the admission reasons above.

`runs-list-v1` contains `runs` summaries, history-coverage metadata and snapshot
time. Without `--all`, retain active/waiting queue order and current
`ID STATUS KIND NAME` text columns. A row whose lease is lost shows
`orphaned` as its displayed STATUS, including in plain text; retain its scheduling
phase separately in JSON. This observation does not recover the run. With `--all`, add unresolved entries and
settled history newest first, deduplicate by ID and use
`ID STATUS KIND NAME EXIT CLEANUP` columns. Shell/controlled-session queue entries
remain visible; completed history is ordinary-app only. List never does an engine
probe. Unknown/corrupt ownership is not silently skipped.

List/inspect exit 0 when a valid observation is emitted (including not found or
engine unreachable), 1 for lock/state/access errors, 2 for usage errors. The JSON
mode emits a bounded error envelope when no observation could be made. Existing
app exit-code mapping stays; a workload exit 1 and a Reploy failure can share a
CLI code, so automated callers inspect the structured run result.

## Stop, cleanup and atomic-publication boundaries

`runs stop` selects one run in one deployment; the ID confers no new authority.
Waiting/admitting work is canceled before create. Started work uses persisted
live ownership and exact pinned endpoint; verify full ID and ownership labels
before control. During uncertain create use planned name only to discover and
verify the full ID. Never delete a modern container by name alone. Once removed,
inspect the exact ID again to establish absence. If the ID was already absent,
preserve any earlier exit fact and otherwise report `exit-unobserved`.

Before changing engine state, durably retain pending cleanup/control intent. On
success, record terminal/cleanup facts in live ownership, publish the final history
projection, then remove the live/cleanup entry. Crash between writes is repaired
from retained ownership by the next mutating operation. A projection failure
leaves pending evidence; it does not reopen scheduling for the same invocation.
Eviction never deletes an entry with remaining live ownership, including a
terminal-publication backlog. A late client must not resurrect removed work or
overwrite an intervening stop decision. Every queue-removal path uses this order.

`run-stop-v1` includes `run_id`, `found`, `action` (`canceled`, `stopped`,
`reconciled`, `none`), `complete`, `result` (the run observation or null) and bounded
error codes. Text prints `RUN_ID: action; process=...; cleanup=...` or an unavailable
message. Exit 0 means complete or unavailable/already settled; unavailable has
`complete:false` and never proves settlement. Exit 1 means incomplete/refused
(timeout, ownership mismatch, engine/state/publication failure); exit 2 is usage.
JSON errors do not carry raw engine output, environment or credentials.

The single overall deadline includes a final publication allowance: reserve up
to 1s of the supplied budget (or one tenth when shorter) for a cancellation-detached
but still absolute-deadline-bounded final record attempt. There is no extra grace
beyond `--timeout`. If publication cannot finish, the prewritten cleanup intent
remains authoritative and the response reports incomplete. Unrelated automatic
recovery consumes the same budget, may defer other cleanup and cannot extend the
target request indefinitely. Repeating stop never starts work. Stop is serialized
with admission/completion; its engine operations remain under the existing control
lock, unlike read-only engine probes.

Shell and controlled-session stop retain their existing lifecycle/authority
paths; do not apply ordinary-app labels or manufacture app history for them.
Their structured result states `kind` and `assurance:legacy` or
`controlled-session` as appropriate, with unsupported facts unknown. Their control
calls must still obey the stop request budget. No new shell/session guarantee.

Legacy ordinary records without pinned endpoint/labels use the existing legacy
cleanup path and local endpoint resolution, never become modern strong-ownership
records, and report `assurance:legacy-unverified`. This explicit compatibility
branch preserves old cleanup; it is not fallback for a modern record. Missing or
mismatched fields in a modern record refuse control. Old binaries may reject
extended queue/state fields: downgrade requires completing outstanding modern
runs with the supporting binary, then a compatible restage/reinstall. No automatic
state stripping or destructive downgrade migration.

Control force/drain shares the verified ordinary stop helper. After its existing
queue/drain wait reaches resource settlement, give that entire phase a total30s
budget for all targets, lock reacquisition, engine calls and terminal publication.
Reserve the final half of the remaining phase budget for forced removal,
verification and publication; divide the remaining graceful-stop allowance fairly
among remaining targets, capped by each target's configured grace. Do not give
early targets their full grace while starving later ones. An engine stall may
still exhaust the phase; preserve unresolved ownership and refuse destructive
advance instead of claiming completion.

Commit each target's terminal facts/history and retirement as it completes, so a
retry skips completed targets and continues pending ones. Never multiply the30s
budget by run count or reset it per call. Compared with today's sequential full
engine grace per target, grace can be shorter and restart/uninstall --force may
refuse on phase expiry where it previously waited longer. These compatibility
changes belong in whole-HLD acceptance. Explicit --wait/--drain workload wait,
build phase and whole control command are not covered by this phase budget.

## History settings and state lifecycle

```yaml
environment:
  settings:
    run_history:
      limit: 100
      # max_age: 30d
```

Proposed validation: typed known fields; `limit` integer 0..1000, default 100;
0 retains no settled detail. `max_age` is optional, no default expiry; positive
whole-second duration with `d`=24h, `h`, `m`, `s`, up to 3650d. Reject null, floats,
negative/empty/zero-age values, fractional seconds and calendar units. Omitting
settings/limit restores 100; removing max_age restores no age limit at the next
successful stage/install settings update. All-default settings normalize to nil;
use `Settings *EnvironmentSettings` with `json:"Settings,omitempty"` to preserve
old resolved-wire bytes. No existing keys move under settings.

A settings-only change uses existing image reuse and lock rebinding without
changing the CurrentBuildMatches equality predicate. Stage already publishes the
new desired blueprint into state; the reuse candidate document and selected state
come from that same state under the build lock. Keep Settings out of derived
package-request, runtime-policy and verifier inputs so an otherwise eligible
existing image can reuse. Keep the single full-content BlueprintDigest and all
identity-policy comparisons. Existing rebindCurrentBuildLockV1 publishes the new
full-content lock/generation on the same image; no second digest role or modified
provenance check. Tests cover the real stage -> build -> reuse -> rebind journey.

The owner accepted changed generation and possible waiting-run cancellation/retry.
Effective retention settings are read from current state.Blueprint immediately
after successful stage; app execution can remain stale until build/rebind finishes.
Installed settings arrive through the existing install-from-staging path. Existing
non-reuse classes stay: restaged identity-policy deployments; application tools;
source-builder or Python-binding locks; missing provider cache/base image. These
can rebuild even for settings-only changes. The sandbox may use these classes:
this feature does not promise reuse for them or bypass their evidence checks.

History records contain bounded status and terminal provenance, not logs, raw
argv/env, credentials or agent workspace. Proposed hard record bound 8 KiB;
file bounds derive from limit<=1000 plus <=256 protected ordinary invocations and
bounded headers. Both are engineering budgets to validate with canonical samples.
Cap new protected invocations at 256; refuse new app admission rather than delete
ownership. This deliberately caps outstanding waiting as well as active/admitting
ordinary app invocations, adding a queue-depth limit to existing `--wait` behavior.
It remains a proposed compatibility change for whole-HLD approval. Queries/stop/recovery remain available. Legacy/shell state is separately
validated and does not become hidden unbounded ordinary history.

Evict only terminal records with cleanup verified-absent or not-needed, or
explicitly abandoned-unverified
records with no remaining live ownership. Use one terminal history limit for
both; deliberate abandonment does not create an unbounded audit registry.
Prune on mutating run operations/settings updates, never reads or a timer. Age
starts at first `settled_at` for verified completion or `abandoned_at` for
acknowledged abandonment; both use the same effective retention clock; either age or count permits eviction. Sort by
that terminal retention time then ID; preserve unresolved ownership despite limit reductions.
Keep a monotonic effective retention clock (`max(previous, now)`), and assign
`settled_at` from that same effective clock. Clock rollback cannot give new records
a false age after a corrected forward jump. Expiry does not imply clock accuracy. Completion history is local
to each staging/installed directory; no shared database.

Stage/install/update preserve history and apply operational settings without an
image rebuild solely for retention. Staged removal and installed uninstall must
reconcile or refuse unresolved ownership before deleting the deployment state;
only an already committed explicit abandonment retires the selected uncertain
owner without verified cleanup. Other unresolved owners still block removal;
integrate in control admission and actual provider/staged removal paths, not only
the terminal-state guard. Settled history is deleted with its deployment. Existing
state without history stays readable. A new nondefault Settings field can make
state unreadable by an older binary, not merely YAML; document minimum version
and downgrade restrictions. Legacy completed runs cannot gain retrospective facts.

A permanently unreachable pinned endpoint can leave known-created ownership
protected and block teardown indefinitely. The approved abandonment exception
requires an absent uncertain create and does not cover this case. Restore the
original endpoint for checked cleanup, or obtain a separately authorized manual
recovery outside Reploy. This delivery adds no generic forget/teardown override,
and ordinary operations never delete that state to bypass the block. A foreign
container colliding with the planned name similarly blocks stop and abandon:
resolve the foreign resource through its own operator authority, then retry;
Reploy never removes or adopts it. These are explicit current limitations.

## Qualification and readiness

[Engineering plan](engineering-plan.md) includes ordinary completion, lost receipt,
wait cancellation, pre-create failure, uncertain daemon completion, engine failure,
control force/drain, competing terminal writers, projection-write failures,
retention pressure, settings-only reuse and teardown protection. Native Linux,
macOS and Windows qualification is required; current Linux arm64 and macOS target smoke are Docker
optional, and Windows smoke skips Docker. Only Linux amd64 has the separate
pinned-daemon CI coverage; optional target smoke is not mandatory Docker proof. Cross-compilation and skipped probes
are not proof of native Docker behavior. Experimental backend limits remain.

All requirements retain owners: launch correlation in the existing app path;
read-only independent observations in list/inspect; bounded exact recovery in
stop/control/recovery; compatible admission, streams and portability throughout;
metadata limits and per-deployment history in the existing state layer. A frozen
unknown is reported as unknown, not repaired by narrowing a success claim.

No implementation readiness or runtime truth is established by this draft.
Finite remaining LLD work: exact queue-extension wire validation, crash-prefix
ordering across the two existing state files, endpoint daemon-identity checks,
portable file publication qualification, settings-only reuse/rebind integration and native failure tests. If those expose a material gap, preserve it
and return the affected decision. Multi-identity and its blocked workflow operation
remain untouched; later reconciliation must use its supported recovery process.

## Explicit uncertain-create abandonment

The owner approved an exact-run exception, not implicit forgetting by timeout or
force. `runs abandon RUN_ID --acknowledge-unverified` is a mutating operator
action within the selected deployment's normal authority. It releases management
responsibility, never kills/removes a resource or proves it absent forever. It
can free a protected slot and unblock deployment removal; a delayed container
may still appear afterward and becomes the operator's responsibility.

Preconditions: modern ordinary app ownership in uncertain-create state; no held
client lease; a successful bounded read-only check of the recorded exact endpoint
currently finds no owned container. A live owner, known created/running/exited
container, ownership mismatch, engine failure or a different run kind refuses.
The operator must use normal stop for a known owned container. Missing acknowledgement
is usage error. No convenience run, pressure eviction, next-operation recovery,
existing --force or uninstall implicitly selects abandonment.

Use the same overall30s default request budget and in-budget publication allowance
as stop. Under the operation lock, verify preconditions then commit exact-run
`abandon-intent`, including observed unknowns and the explicit acknowledgement.
Publish a terminal `abandoned-unverified` history record with `managed:false`,
`cleanup_state:unknown`, unknown process/exit facts preserved and `abandoned_at`.
Only after durable publication retire that live/cleanup owner and release its
protected slot. Interrupted publication/retirement is repaired from the retained
intent by the next mutating operation. Once abandon-intent is committed,
its repair only publishes and retires; it does not probe, stop or remove a
container that appears later. This rule takes precedence over ordinary uncertain-
create recovery and never turns abandonment into cleanup success. Do not retire another run or erase its pending evidence.

History includes abandonment among its bounded terminal records, with the same
limit/optional age and no new knobs. An abandoned record's settled_at remains
null; its abandoned_at supplies retention order/age. Export it if longer evidence
is required. Removing the deployment deletes it with other history.

`run-abandon-v1` returns run_id, found, action (`abandoned` or `none`),
management_released, cleanup_verified (always false), the retained observation
and bounded reason/error codes. A confirmed prior abandoned record is idempotent
without new engine control. Exit0 means retirement committed, exit1 means
incomplete/refused (including unavailable history, which proves neither prior
retirement nor its absence),
exit2 is usage. Return oldest_retained_at/evicted_count on unavailable history;
confirmed idempotency lasts only while the abandoned record is retained, and
limit0 may erase it immediately. Stop exits0 on unavailable, whereas abandon
exits1 because management release cannot be confirmed. Text explicitly says `abandoned; cleanup unverified`. Extend
availability with `abandoned`, phase with `abandoned`, terminal_cause with
`abandoned-unverified`, and use unknown engine outcome fields honestly. Reads
and list --all display this distinct status. A live intent pending final
retirement remains unresolved and consumes capacity.

Host boot-session change alone has not been shown to exclude delayed engine work
across every supported adapter; it is not promoted to portable settlement proof.
A genuinely received, verifiable daemon rejection can establish failure, while
CLI exit125 or unstructured stderr alone cannot. LLD must specify a provable
classifier or retain uncertainty. These are evidence questions, not decisions
that human approval can make true.

Some ordinary create failures, including missing images with --pull never or
invalid daemon-side mount requests, can leave absent uncertain-create ownership
if no reliable received-rejection classifier is available. They then require
explicit acknowledged abandonment, including for calls without --run-id-file.
Pre-dispatch engine binding failure can still establish no create dispatch. This
compatibility cost belongs in whole-HLD acceptance; do not silently treat CLI125
or arbitrary stderr as conclusive just to avoid the operator step. LLD may prove
a narrower reliable classifier, but no such runtime proof exists yet.
