# Ordinary app-run recovery requirements

Status: approved for design, with owner-approved uncertain-create abandonment
and settings-reuse amendments. Affected review pending; not implemented.

## Goal and scope

A caller must be able to identify an ordinary Reploy app invocation after its
client disappears, inspect its execution and cleanup facts without effects, and
request bounded stop/reconciliation of its exact owned resources. A process exit,
missing queue entry or successful control command must not stand in for verified
process settlement or removal.

This is a core Reploy interface prerequisite for automated clients. It is separate
from workload-specific agent/session policy and the multi-identity delivery.
Design work only is authorized. The history policy and the two amendments below
are accepted requirements; complete HLD/API and implementation approval remain
separate gates.
The new feature must preserve Reploy portability across its currently supported
Linux, macOS and Windows hosts and existing ordinary app runtime paths. Reuse
shared behavior and existing platform adapters; include actual platform-specific
engineering and qualification in the estimate. Do not reduce core feature support
to the sandbox consumer's initial Linux/Docker qualification target. Existing
experimental engine limitations remain explicit; no new backend or mapped-execution
activation is implied. No implementation, stack rebase,
credential access or runtime/container execution is authorized by this draft.

## Required behavior

1. Durable caller correlation before a workload may start, including lost receipt
   and uncertain-start windows; duplicate/conflicting launch requests never replay.
2. Exact read-only structured observations after launch/client loss and completion,
   including terminal/process/removal/pending-cleanup facts with honest unknowns.
3. Bounded stop/reconciliation through existing Reploy ownership, exact engine and
   cleanup authority, retaining evidence after scheduling queue removal. The sole
   explicit abandonment exception below retires management without claiming
   process settlement or cleanup.
4. Preserve ordinary non-opt-in behavior, native stdout/stderr/exit meaning and
   multi-identity admission/refusal. An identifier is correlation, not a credential
   or permission to launch mapped work or control another deployment.
5. Acceptance must exercise normal completion, wait/queue cancellation, interrupted
   client and receipt publication, timeout, unreachable engine, stale/mismatched
   ownership, duplicate keys and failed/deferred cleanup. Observation alone has no
   state/build/auth/recovery effects.
6. Reuse current run locks, leases, generation ownership, container cleanup and
   protected publication. Avoid a new registry, daemon, controller or receipt
   authority. Source reading must establish the smallest public delta.

## Run history settings

Keep the run metadata in each staging or installed deployment's own `.reploy/`
state directory, with separate history per deployment. No global history database.
A run is one invocation attempt of an ordinary app command, not its reusable
prepared environment, workspace or native conversation. A continuation launches
another invocation with its own lifecycle facts.

Add an optional, explicitly typed blueprint section:

```yaml
environment:
  settings:
    run_history:
      limit: 100
      # max_age: 30d  # Optional example; no age limit by default.
```

- Default: retain the most recent 100 terminal records: completed and fully
  cleaned-up runs, plus deliberately abandoned-unverified runs under the explicit
  exception below. Abandonment never counts as verified cleanup.
  Omitting `settings`, `run_history` or `limit` uses 100. There is no age expiry
  unless `max_age` is explicitly set. Both count and age controls ship in this
  delivery; `max_age` is not a later feature.
- When `max_age` is configured, a settled record is eligible for eviction when
  either the count limit or that age limit is exceeded. Precise age clock/event
  and validation rules belong to the concrete HLD contract, not an inferred
  promise of a background timer.
- Running, uncertain-process and unresolved-cleanup records are protected from
  automatic eviction and do not consume the completed-history count. Reducing
  a limit or an old record reaching its configured age cannot discard resource
  ownership or turn unknown settlement into success. Explicit acknowledged
  abandonment is the narrow exception; neither age nor pressure invokes it.
- Records hold bounded status/ownership/cleanup metadata, not application logs,
  output, workspace or credentials. An 8 KiB per-record metadata cap is a proposed
  engineering target, not a measured size or bound on all unresolved ownership.
  At the default count this is at most 800 KiB of completed-record payload, plus
  filesystem/index/atomic-publication overhead and separately protected records.
- `environment.settings` admits known validated fields; it is not an arbitrary
  settings bag. This change adds only run history. Existing concurrency/terminal/
  runtime key locations remain unchanged; no parallel alias or schema migration.
- Exact private layout, eviction timing, safe observation of expired records,
  duplicate-key lifetime after eviction, unresolved-record resource bounds and
  how settings changes propagate are engineering/public-contract work to resolve
  before implementation readiness. Recent-history eviction must not silently
  permit replay of an uncertain launch.

Acceptance includes default count/no-age behavior, optional age expiry, configured
count changes, independent staging/installed histories, and retained unresolved
records under count/age pressure on supported hosts. An inspection must not prune,
reconcile, refresh or otherwise mutate deployment state.

## Boundaries to settle in design

- Public invocation selector and launch/inspect/stop command shapes.
- Concrete bounded storage/eviction and duplicate-key semantics under the selected
  count/optional-age policy, plus old-record and old-command compatibility.
- Exact existing operation/host/runtime coverage and evidence needed before a
  stopped/removed fact is established. Preserve existing portability and document
  real engine limitations; cross-compilation alone does not prove host behavior.
  Stronger unqualified claims must refuse.

## Observable acceptance and failure behavior

- A new tracked invocation joins its caller identity to exact deployment, generation
  and owned resources before workload start. Simulated client/receipt loss at each
  launch boundary can still be queried or remains explicitly uncertain. Repeating
  a key never silently repeats the workload.
- Query an active, completed, cancelled, interrupted and cleanup-pending invocation
  by its exact public identity. The query changes no deployment/build/recovery/
  credential/resource state, including no automatic history pruning. Unknown start,
  native exit, process settlement, engine reachability and removal stay independent.
- Stop/reconcile serializes with the existing deployment lifecycle and acts only on
  exactly owned resources. Its complete operation, including lock/engine calls and
  cleanup, is bounded. Queue absence, host-client exit and timeout cannot produce
  a false stopped/removed or successful-cleanup claim. Pending work remains visible
  and retryable without starting a second workload or creating another authority.
- Two deployments and concurrent invocations remain independently selected;
  foreign keys, engine changes, stale generation or resource replacement cannot
  redirect control. A historical generation can be inspected without granting new
  execution authority or falsely relabelling current resources as that old run.
- Terminal history is per deployment and defaults to 100 records without age
  expiry, including the explicitly abandoned-unverified exception. Qualify count eviction and explicitly configured age together, protect
  unresolved records and preserve useful missing/expired-query behavior. Eviction
  and duplicate-key safeguards must fit together; no indefinite or unbounded store
  may be smuggled in as a second deduplication registry.
- Use the existing portable lock, boot/session, bounded atomic-record and local
  engine primitives where they suffice. Native tests must establish platform-
  specific behavior where required; common fixtures and cross-compilation do not
  alone prove interruption/recovery on another host. Include this work in sizing.
- Existing untracked command behavior, stream/exit meaning, local endpoint trust,
  staging/installation separation and mapped-execution guards remain compatible.
  Reject unsupported new runtime guarantees explicitly, not by silently selecting
  another engine, command path or weaker ownership proof.

## Approved recovery and settings amendments

For an absent uncertain-create invocation whose client lease is lost, expose an
explicit exact-run operator action to stop tracking it with acknowledgement of
unverified cleanup. It may release the protected slot and permit deployment
removal even though a delayed container might still appear. It must retain an
`abandoned-unverified` terminal record before retiring live ownership, preserve
unknown process/cleanup facts, and never report verified absence or successful
cleanup. It cannot apply to a known running or ownership-mismatched container.
Normal stop, timeout, capacity pressure, age/count pruning, reboot, convenience
launch and generic force options must not invoke this exception automatically.
The abandoned record is eligible for the same bounded terminal history retention;
callers export it if they need evidence beyond that history or deployment removal.
This is a named owner-approved exception to retaining unresolved management, not
a truth fix or a proof that the external resource is gone. Acceptance must cover
refusal without acknowledgement, refusal of active/mismatched ownership, durable
retirement ordering, preserved unknowns, no engine control during abandonment,
slot release and later teardown.

A run-history settings-only update must reuse an otherwise reusable container
image rather than rebuild it. The existing full-content blueprint lock digest and
normal generation publication may change; queued invocations may be canceled for
generation change and need retry. Reuse must preserve all other eligibility and
identity-policy checks. Do not introduce a second digest role or weaken complete
blueprint/provenance checks merely to avoid an image rebuild. A separate existing
reuse restriction still applies; settings do not override it. Acceptance compares
image identity, full lock digest, effective settings and waiting-run behavior.

## Ownership and exclusions

Reploy owns correlation records, observations, run admission and exact resource
control. Callers own task policy, deciding whether to resume or retry, and any
long-lived export they need beyond recent history. Record retention does not retain
an agent conversation, restore checkpoints or promise replay safety for external
side effects. The identity is not authentication and does not override normal
filesystem/deployment authority. Retain no raw argv, environment values, credentials
or application output in status records; permit only bounded deliberate metadata.

No global configuration file/database, background reaper, native agent framework,
general orchestration, multi-identity activation, endpoint policy redesign or
consumer migration is part of this core delivery. The blocked multi-identity
campaign remains untouched. Any later base change/rebase must use its supported
procedure after its pending candidate operation is reconciled, followed by affected
qualification. This design creates no shortcut through that boundary.

## Delivery decision

Produce requirements, a concrete reviewed API/architecture and an engineering plan
with separate production/test line ranges. The earlier 700–1200 / 1200–2000 ranges
were rough conversation estimates, not an approved constraint or current forecast.
Keep shared foundations counted once. Report uncertainty and multi-identity shared
files/contracts. Do not silently absorb the blocked campaign or its repair work.
