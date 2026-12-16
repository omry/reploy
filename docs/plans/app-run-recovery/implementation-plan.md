---
plan_key: reploy-app-run-recovery
slice_convention: hierarchical-v1
slice_inventory: {"executable": false, "path": "slices.json", "sha256": "506d804f6d685d8ecee678dcfe4a19ebe18417ec8db37f123a31174153b0b0ce"}
---
# Ordinary app-run recovery implementation plan

Status: detailed draft for review; implementation is not authorized.
The [requirements](requirements.md) and [HLD](high-level-design.md) are approved.
Their dated status paragraphs predate closeout; exact current approval and review
are in [formal closeout](supporting/high-level-design/formal-closeout.md).
This plan is the sole plan-key owner. [slices.json](slices.json) is its canonical
ordered inventory; [overview.md](overview.md) is the short front page.

## Scope and responsibility

Deliver portable ordinary-app correlation, honest observations, exact recovery
and bounded recent history through existing Reploy primitives. Callers retain
task/resume policy and long-lived evidence. No daemon, second controller, global
registry, agent adapter, consumer migration or multi-identity activation.
All six slices deliver the agreed scope; the provisional engineering sketch is
historical estimate context, not another delivery inventory.

Use baseline main `e84d2fa35acffe2637db1d5fb113cd4ba7b2ad9e` for planning.
Before delivery, reconcile intervening source changes through ordinary affected
review. Do not rebase or repair the blocked multi-identity campaign here.
[Source and estimates](supporting/implementation-plan/source-and-estimates.md)
records inspected foundations and units. Total forecast: **1,700–2,500 production
lines; 2,750–4,000 test lines**, incremental final content. Per-slice ranges and
responsibilities are owned only by the inventory.

## Package interfaces and ownership

`internal/deploy` owns strict types, file validation, durable queue/history writes,
lease snapshots and receipt publication. It does not invoke an engine.
`internal/dockerdeploy` owns app lifecycle transitions and exact engine evidence.
`internal/cli` validates options, renders observations and maps exit results.
Existing operation-lock and mapped-execution guards remain authoritative.

Extend `CurrentAppCommandRunInputV1` with `RunIDFile string` and thread it through
the existing app options/parser, without parsing workload arguments differently.
Use typed internal results to separate verified workload exit, attach/client exit,
interruption, cleanup deferral and actual Reploy failure. Do not encode a warning
as an error and then rely on string matching to recover exit 0.

Add deploy operations for read/write app ownership, terminal history projection,
non-mutating lease snapshot and exclusive receipt publication. They require the
held operation lock where state is involved. Read-only methods use `AcquireExistingOperationLock`, the same exclusive lock
without file creation; concurrent readers still serialize. Writes require
`RequireWritable`. Helpers use existing canonical and
atomic-state facilities. They do not reacquire an already held lock.

Observation helpers take context, deployment directory, run selector and options;
return typed `run-inspect-v1`, `runs-list-v1` or `run-stop-v1` objects as specified
in HLD. Abandon returns the HLD `run-abandon-v1`: run_id, found, action (`abandoned`
or `none`), management_released, cleanup_verified (always false), retained
observation and bounded reason/error codes. A committed retirement uses abandoned;
a confirmed retained prior abandonment uses none without engine control. Missing
history exits 1 with coverage facts because retirement cannot be confirmed. Text
says `abandoned; cleanup unverified`. Observation availability/phase is abandoned,
managed is false, terminal_cause is abandoned-unverified, and process/exit/cleanup
unknowns remain honest. `runs stop` on an already-abandoned run separately returns
run-stop-v1 with action none; abandonment is never stopped/reconciled.
Legacy shell/session control remains routed through its existing implementation.

An injected engine interface supplies deadline-aware inspect/start/stop/remove
calls; create retains the explicit caller-cancellable limitation below. Each call takes the same pinned local endpoint and absolute context
deadline. Inspect returns typed identity, state and optional exit facts, never
unbounded raw output. Tests inject every dispatch/publication boundary through
existing backend seams; do not create a production fault-injection framework.

## Durable records and validation

Extend `LiveRunQueueV1` with optional sorted `AppInvocations` encoded as
`app_invocations,omitempty`. Absent/empty normalizes to omission. Keep schema
`live-run-queue-v1` and old canonical bytes when absent. An app ownership entry
uses its run ID as identity; Runs remains scheduling authority. Modern apps never create legacy Cleanup rows; their own AppInvocations entry
retains pending cleanup. Cleanup remains legacy-app/shell only. Reject a Cleanup
row whose RunID also appears in AppInvocations, preventing legacy name-based
removal of a modern resource by construction. ControlledSessions and shell rows retain their
existing schema and semantics. Modern Runs rows leave LiveRunV1.Container empty;
the full resource identity lives only in AppInvocations. RecoverLiveRunQueueV1
skips legacy Cleanup synthesis for any ID with a modern app owner, even when
reading an intermediate scheduling row with a name. Cover owner death after
create and scheduling removal: queue remains valid and exact modern recovery
still works, with no name-based Cleanup entry.

An app entry contains: run ID, command name, environment/deployment identity,
generation reference, build identity, boot session, phase, started fact,
optional pinned endpoint/daemon ID/planned name/full container ID, optional control intent,
terminal cause, optional verified engine exit and finish time, optional client
exit, cleanup state, reason codes and pending projection facts. Initial phase is
admitting, started is no. Endpoint/daemon ID/name/expected labels are required together at
creating; full ID is required at created/starting/running. A creating record with
no ID is an uncertain external create, regardless of client/boot state.

Use exact HLD enums. Unknown optional facts are explicit nulls in public results;
private optional fields may be absent. Reject partial modern entries rather than
routing them to legacy cleanup. Validate run pattern, SHA256 build identity,
64-lowercase-hex container ID, local unix/npipe endpoint, safe single-line names,
valid generation/boot identity, enum combinations and sorted unique reasons.
Keep immutable identity fields immutable. Entry merges only fill compatible
unknown facts and preserve the first committed terminal cause and verified exit.
A control intent cannot overwrite an already durable natural exit.

Bound each encoded app owner or terminal record to 8 KiB. Bound individual free
text to 1,024 UTF-8 bytes and reasons to 16 known codes; reject before dispatch if
required metadata cannot fit. No raw argv, environment, output, credential,
caller-file path or engine stderr is retained. Check encoded size before commit,
not just decoded Go struct size. Cap protected modern ordinary owners at 256,
including admitting, waiting, cleanup and terminal-publication backlog. Allocate
with at most 8 ID attempts, checking Runs, Cleanup, ControlledSessions, app owners
and retained history. Exhaustion refuses; it never evicts ownership.

`run-history-v1` stores sorted terminal records, a ratcheted `effective_now`,
saturating uint64 evicted count and coverage time. An absent file means empty
history. A terminal entry retains the same observation/provenance subset and
`settled_at` or `abandoned_at`. Never both. Only verified no-resource/removed or
explicitly abandoned owners can project terminal history. History is not a
control authority. Duplicate IDs with conflicting identity/facts are corruption.

Private app/terminal wire fields follow canonical-json-v1: exit codes, counters
and duration seconds are unsigned canonical decimal strings (zero is "0", no
sign/leading zeros, exact parse/format round trip and range checks). Engine exit
is 0..255; an out-of-range engine value becomes unobserved (null public exit,
exit_source:unobserved and exit-unobserved reason), not a malformed persisted
record or blocked ownership. Client process exit uses existing CLI mapping.
Counters saturate at uint64 maximum. Times are canonical UTC RFC3339 strings
with exact parse/format round trips; no Go time.Time or numeric values enter
canonical.Marshal. Public JSON retains HLD integer/null fields via ordinary
encoding/json conversion; private strings do not change public schemas. Blueprint
settings retain the existing ResolvedDocumentV1 JSON-in-string envelope, which
already handles numeric resolved fields. No canonical encoder changes.

Use canonical JSON and existing regular-file/owner protections. Limit history
read size to `16 KiB + (1000 + 256) * (8 KiB + 2)`; protected projections can coexist
with the maximum retained eligible count. Read at most bound+1 before decode,
reject overflow/unknown/duplicate/noncanonical fields and invalid ordering.
Queue validation caps the new array/entry payload; preserve existing treatment
of unrelated legacy/session arrays instead of imposing a new global queue cap.
Keep the existing whole-queue reader contract; this change bounds the added
ordinary-app payload, not allocation for maliciously large pre-existing queue
files. Preserve canonical validation. List results include every validated source
record; do not truncate unknown owners to fit rendering.

Every queue copy, merge, dedup, emptiness test, lease-retention calculation and
removal guard must preserve AppInvocations. In particular audit
`commitLiveRunQueuePathV1`, `RecoverLiveRunQueueV1`, completion/removal helpers,
`commitRemovalQueueLockedV1` and all its callers. A scheduling row disappearing
must not remove resource ownership or its lease evidence.

## Publication and retention transactions

All deployment writes serialize on the existing operation lock. There is no
atomic transaction spanning queue/history/caller file. Preserve these prefixes:

| Step | Durable fact before the next effect | Recovery after client loss |
| --- | --- | --- |
| 1 | Validate receipt target, flags and normal deployment/build/mapped guards | Existing target refuses without recovery or engine activity. |
| 2 | Lease and admitting app ownership | No create intent means never started; finalize canceled. |
| 3 | Complete exclusive durable caller file, when requested | File is retained; workload cannot start without success. |
| 4 | Queue admission or cancellation | Await preserves original generation; canceled work never creates. |
| 5 | Endpoint/daemon ID/name/labels and creating intent | No ID remains uncertain; absence is not settlement. |
| 6 | Full created ID, then start intent | Inspect exact resource; created alone is not started. |
| 7 | Captured terminal and pending cleanup facts | Retry cleanup without losing exit evidence. |
| 8 | Verified cleanup facts in live owner, then terminal history | Repair projection; retain owner until projection succeeds. |
| 9 | Retire live owner/cleanup/queue rows, then prune eligible history | History may expire; receipt path still prevents reuse. |

At step 3, pin the existing parent using `fsowner.OpenDirectory`; create a known
random temporary file under it, mode 0600; write `<RUN_ID>\n`, apply parent-derived
ownership before linking, sync and close. Unix publishes through non-replacing
hard link and syncs parent; Windows uses non-replacing MoveFileEx with write-through
and existing Windows durability conventions. Do not use replace semantics.
Validate destination absence before allocation and again atomically at publish.
Use descriptor-held parent operations and verify parent identity around any
path-based platform call. Unsupported filesystems refuse before launch.
Only remove the exact temporary created by this attempt. Never remove the caller
path, including if parent sync fails after successful publication. Such a failure
means no workload launch and a retained canceled/repairable attempt.

History publication precedes owner retirement even for limit 0. Protected
projections do not count toward the eligible limit until retirement. If retirement
fails, reads prefer retained live ownership and pruning skips it. A replayed
projection upserts the same record idempotently; it cannot assign a fresh terminal
time, duplicate the count or overwrite facts. If history already contains a
conflicting record, retain live state and fail. After successful retirement, prune
in another atomic history write. A crash before pruning may leave bounded extra
records; readers neither prune nor claim policy maintenance occurred.

Prune on mutating run operations and successful stage/install settings updates.
Slice 2 owns the shared deploy history-prune operation and its integration in
dockerdeploy/desired_state_stage.go and provider_install_run.go/backend. Invoke
it after the successful state/settings commit under the already held destination
operation lock, never during preflight or against the source deployment history.
Prune failure emits a bounded maintenance warning and retains previous history;
it does not roll back/fail the already successful settings update or delete live
ownership. Subsequent mutators retry. Add direct stage/install failure-path tests.
Take `effective_now=max(previous_effective_now, wall_now)`. Assign first terminal
retention timestamp from this same clock; carry it in the live pending projection
so repair preserves it. Keep newest eligible records by (retention time, run ID);
evict when count or explicitly configured age is exceeded. Increment coverage
counter once for each actual removal, saturating on overflow. `oldest_retained_at`
is the oldest retained terminal retention time, null when empty. Count/age changes
never remove live ownership. No timer, read repair or per-ID tombstone.

## Settings and image reuse

Add optional `EnvironmentSettings` and `RunHistorySettings` to blueprint syntax,
resolved model and strict persisted-wire decode. Omitted groups/limit mean 100;
optional max_age has no default. Reject explicit null, unknown keys, floats,
limit outside 0..1000 and invalid durations. Accept positive whole-second sums
of `d`, `h`, `m`, `s` units up to 3650d; reject fractional units/seconds, signs,
calendar units, repeated units and overflow. Normalize the duration to seconds
internally and all-default settings to nil. Keep old absent resolved-wire bytes.

Document the compound grammar in shipped reference/help: one or more unsigned
integer-unit terms, units d/h/m/s each at most once in descending order; examples
30d and 1d12h. Sum must be positive whole seconds within 3650d.

Keep Settings out of package requests, runtime policies and startup verifier
inputs. Keep the one full-content BlueprintDigest and all current-build/identity
checks. Test actual stage -> build -> existing reuse/rebind -> install. Eligible
images stay identical while full lock/generation can change. Identity policies,
application tools, source-builder/Python binding and missing cache/base remain
non-reuse cases. Retention reads current state.Blueprint after stage; app readiness
can remain stale until build/rebind; installed settings use install-from-staging.

## Engine identity and execution

Resolve/verify local endpoint through existing docker_endpoint helpers, then pin
all calls by clearing DOCKER_CONTEXT and setting the captured DOCKER_HOST. No
ambient endpoint fallback. Before create, query bounded `docker info --format
{{.ID}}` on that target and persist its nonempty bounded daemon ID with the
endpoint. Failure before dispatch refuses launch with no create. Before control
or treating absence as verified (including abandon eligibility), query and compare
the current daemon ID; bracket the inspection/control sequence with a matching
post-query before committing cleanup truth. Changed/unavailable identity retains
ownership, leaves absence unknown and reports ownership-mismatch/engine-unreachable.
Never turn an ID miss on a different daemon into successful cleanup. Use the same
request deadline for identity probes; no new full budget per query. For one
request/settlement phase, query once per endpoint before its first engine action
and once before each commit batch for that endpoint. Reuse the pre-query within
that request only; never cache across requests or query info for each inspect call.
Failure or budget expiry keeps unresolved state; do not enlarge the 2s/30s budgets.
Read-only inspect brackets its engine observations with bounded matching daemon
queries after releasing the snapshot lock; mismatch/unavailable identity yields
container mismatch/unknown with existing ownership-mismatch/engine-unreachable
reasons, never absence from another daemon. List remains metadata-only. This is an
existing engine query, not a daemon identity service. Qualify .ID stability across
normal daemon restart and difference across distinct engine data stores. No
unsupported engine gets equivalent verified-absence assurance by assumption;
cloned engine data/hostile endpoint rebinding remain outside this local-engine
trust model. Engine identity cannot prove host-wide process isolation.
Document the new pre-create refusal when a daemon ID is unavailable. Qualify
currently supported Docker Engine/Desktop endpoint paths. If any supported path
has an empty/unstable ID, return its concrete compatibility consequence to the
affected HLD approval gate before dependent delivery; never silently weaken
assurance or support. This is a qualification condition, not an accepted gap. Add the four HLD app labels using persisted run,
environment, generation and build values. Persist create intent before dispatch,
capture create stdout as one full ID, persist it, and dispatch start against that
ID after start intent. Never adopt an ID with wrong labels. Name lookup is only
for discovery when ID was not captured; verify full ID/labels before control.

Classify pre-dispatch validation/exec-start failures as not-created only when the
runner proves no request could have been sent. Any dispatched create with missing,
invalid or error response remains uncertain, including CLI exit 125. This plan
adds no stderr-based daemon-rejection classifier. That is the conservative HLD
compatibility case: ordinary daemon rejection may require acknowledged abandon.
Do not infer settlement from host reboot or repeated absent probes.

A still-live owner on dispatched create error/no usable ID performs one bounded
2s discovery/settlement attempt under its held operation lock, using
context.WithTimeout(context.WithoutCancel(caller), 2s) with one absolute cleanup
deadline even when Ctrl-C canceled create. Verify daemon ID,
planned-name labels and discovered full ID; persist found identity and cleanup
intent, capture facts and remove/verify through the shared helper. Never start
the discovered container. A miss, timeout or unverifiable match keeps uncertain
ownership; close its lease preserving the file and return the original launch
error plus bounded unresolved-cleanup notice. No automatic abandon.
The create dispatch itself retains today's caller-cancellable context without a
new fixed timeout while holding the deployment lock. A hung create can therefore
make other operations reach their lock deadlines; they retain state/refuse, never
report cleanup success. This is an explicit existing limitation, not a newly
bounded create claim. Cover it with a fake blocked create and canceled caller.

Use app kind explicitly in planner/runner/cleanup hook. App create drops --rm;
shell and controlled sessions retain existing behavior. The execution owner keeps
its lease until completion attempt ends; on deferral close it preserving its file.
Never leave the lease locked after the process returns. Reacquire and reread live
state before terminal writes; if another actor retired the owner, do not recreate
it from stale client state or reinsert already evicted history.

On attached execution end, start one 30s completion deadline, capture exact engine
exit outside deployment lock, then acquire lock, record, remove, verify absence,
project and retire within that deadline. Unknown exit keeps attach-derived CLI
status plus warning and null structured native exit. Verified engine exit wins a
disagreement. Pure deadline deferral preserves that CLI outcome and resource;
non-timeout removal, integrity and output publication failures remain errors.
Output publishing still occurs through the existing channel and its failures do
not become cleanup warnings.

Own interrupt sends exact-ID graceful stop before waiting for deployment lock;
keep existing 30s interrupt stop bound and attach cancellation behavior. Capture
terminal facts, then use the completion deadline for recording/removal. Do not
force-remove through config.go before capture/commit. If the client dies before
recording interruption, recovery must not infer natural completion or a known
interruption solely from the resulting engine exit.

## Read, stop, recovery and teardown

List/inspect share one absolute budget from request start (10s default), existing
lock access, strict queue/history snapshot and non-mutating lease probe under
lock. Release lock before engine inspection. List is metadata only. Lease probe
may lock/unlock an existing regular lease but never create/unlink one. Missing
lease means lost ownership, not stopped workload. Capture snapshot and observation
times separately. Do not refresh/prune/recover/build/authenticate on reads.

Merge live rows with history by ID, preferring unresolved live state; preserve
queue order and legacy shell/session rows. `--all` adds non-scheduling owners and
terminal history newest first. Dead owners display orphaned in text. Missing IDs
return unavailable with coverage facts, not proof no work ran. Engine failure is
an honest valid observation; corrupt state/access/lock failure is an operation
error. Public fields/enums/exit codes remain those in HLD. JSON errors use stable
bounded reason codes, never raw engine stderr or secret-bearing command text.

Stop uses one 30s default absolute deadline including lock wait. Reserve min(1s,
10% of supplied budget) for cancellation-detached final publication, still bounded
by that same deadline. Persist other-actor intent before side effects. Pre-create
admitting/waiting runs cancel without create; late admission/start rereads intent
and cannot start removed work. Inspect and verify ID/labels at pinned endpoint;
stop, capture terminal facts, remove exact ID and positively verify absence.
No name-only removal or success from timeout/error-string matching. Already absent
known ID preserves prior exit facts; uncertain creating absence remains unresolved.
Modern partial/mismatched state refuses, never falling back to legacy authority.

Next-mutator recovery reuses the same helper with the existing total 2s cleanup
budget; defer remaining work, possibly force within the budget. Lost lease is not
a crash claim. Recover all non-scheduling owners, not only Runs/Cleanup. For an owner-less already-exited container without committed terminal cause or
control intent, record the verified engine exit and client-lease-lost but leave
terminal_cause null. Neither natural completion nor an intervention can be
inferred from engine exit alone. Live
abandon intent is special: repair only projection/retirement, with no engine
control, even if a matching container appears later.

Explicit abandon requires acknowledgement, lost owner and a creating invocation
with unknown ID whose planned name is absent at its reachable pinned endpoint with matching
daemon ID before and after observation.
Known resources, foreign-name collision, unavailable engine, mismatched identity
or active lease refuse. Persist abandon intent, project abandoned-unverified with
unknown process/cleanup and null settled_at, then retire management. Repair follows
the committed intent without reinterpreting it as cleanup. No generic force,
pressure, timeout or reboot invokes abandon. History retention still applies.

Control force/drain uses the same modern stop helper. Its settlement phase gets
one total 30s after existing explicit workload waits. Allocate the first half
fairly across remaining targets, capped by configured grace; reserve the final
half for force/remove/verification/publication. Commit each completed target and
retry only pending ones. No per-target deadline reset. Budget expiry retains
ownership and refuses restart/uninstall/removal. Earlier explicit workload waits
and builds keep their existing separate timing.

Provider uninstall, pending directory removal, staged removal and the terminal
removal guard all check app owners and pending projections. Never delete evidence
to permit teardown. Already committed abandon is the sole exception for the
selected owner. Permanently unreachable original endpoint/foreign collision still
blocks management; no new forget override. Legacy app/shell/session paths retain
existing weaker assurance and obey overall control budgets. Malformed modern
records never become legacy. Downgrade needs supporting-binary completion and
compatible restage/reinstall, not state stripping.

## Acceptance and native qualification

The inventory assigns every requirement and cross-slice journey an owner. Each
slice runs focused existing package tests plus new failure cases; shared fixtures
belong to their foundation slice. Slice 6 runs the integrated caller-loss ->
inspect -> stop -> fresh invocation journey and settings/teardown acceptance.
Inject a crash after every table prefix and failure of each write, engine call,
lock wait and output publication. Verify state/effects, not just error text.

Qualify count0/default100/max1000, no-age/explicit-age/rollback, 256 protected
owners including queued work, two deployments and simultaneous invocations,
receipt races/lost publication, delayed daemon create, start/stop/client races,
engine mismatch/unreachability, lock contention longer than completion budget,
Ctrl-C during build lock, unknown/conflicting exit, failed/deferred cleanup,
terminal publication crash/retry, abandon delayed-create aftermath, stage/rebind/
install and every teardown path. Hash/list filesystem state before/after all read
formats, including lease file existence and canonical bytes. Assert no engine
side effects from list and only inspect calls from inspect.

Use existing test/CI mechanisms and pinned Docker integration fixtures. Native
Linux amd64 Docker coverage, Linux arm64 Docker-enabled qualification, macOS
amd64/arm64 native filesystem/lock plus Docker, and Windows amd64/arm64 native
publication/lock plus Docker Desktop need distinct evidence. Current optional
Docker target smoke/skipped Windows probes and cross-compiles are insufficient.
Windows interrupt qualification uses its native process cancellation facilities;
SIGKILL cases on Unix use abrupt termination, not assumed portable signal names.
No new engine backend support is implied. Record unavailable host evidence as
pending. No runtime qualification has run during design.

Delivery completion requires tests, actual platform evidence or named accepted
gaps, shipped help/reference documentation, downgrade/limitations notice and a
Changie fragment. This plan cannot pre-accept missing capability or platform
coverage. No owner decision is currently proposed by the detailed draft. Review
and exact detailed-plan approval remain next; implementation needs separate
permission.
