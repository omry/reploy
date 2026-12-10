# Opus review correction record

First report: [opus-review-round-1.md](opus-review-round-1.md).
Follow-up remains pending; these are author dispositions, not reviewer closure.
All edits are design corrections. No runtime truth fix is claimed.

- M1: HLD container/recovery and plan whole-path integration now preserve reap on
  the next mutating operation, per owner1a; use verified ordinary cleanup and
  distinguish intervention from natural completion.
- M2: HLD observation/list and plan group2/4 require non-mutating lease probes and
  every list format read-only. This intentionally removes list-triggered recovery.
- M3: per owner2a, shared build-only projection excludes Settings; keep complete
  blueprint digests for provenance/mapping/policy, audit producers and consumers,
  publish updated effective settings on reuse, normalize defaults and document
  state/queue downgrade refusal. Plan group1 owns this foundation once.
- M4: live ownership stays in extended existing queue/cleanup state. History is a
  projection. Both docs define crash-prefix write order, terminal-cause precedence,
  waiting cancel/generation exits, force/drain and actual uninstall/removal sites.
- M5: admitting live entry and projection precede caller file. All pre-create
  failures have never-started status until eviction. Missing history stays
  ambiguous; coverage counters are descriptive, never proof from mtime.
- M6: overall timeout includes lock wait. Snapshot under lock; engine reads after
  unlock. No extra unbounded publication grace. Permission/missing state are
  errors; no false read-only-account promise.
- M7: per owner3b, ordinary containers drop --rm; verified engine result precedes
  explicit removal, attach-client code remains independent. Running orphans still
  follow1a; no promise they finish naturally.
- m1: representation/retained-unknown fix, not daemon-request settlement. Repeated
  absence/dead lease cannot prove an in-flight create is finished. Keep uncertain
  ownership, retain capacity and retry only inspection/cleanup. No controller or
  forget mechanism added. This limitation remains explicit for final acceptance.
- m2: legacy cleanup uses the existing legacy local-engine path, explicitly weak
  assurance. Modern malformed records cannot fall back. No fabricated guarantees.
- m3: shell/controlled-session paths retain scope/authority; visible active list,
  no fabricated ordinary-app history; stop budget applies to their control calls.
- m4: proposed max settled limit lowered to1000; proposed hard8KiB record bound
  plus256 protected owners. Size remains to validate, not measured truth.
- m5: fsowner, preexisting target refusal and final race, temp leftovers, existing
  parent and no partial-file fallback specified. Caller storage lifetime/limits
  explicit; no hard real-time claim for a stalled filesystem.
- m6: stop/list schemas and columns defined; overall timeout separate from global
  preflight. Final publication allowance is inside, not beyond, the same budget.
- m7: both macOS optional-Docker and Windows skipped-Docker evidence limits stated.
- m8: full overlap and destructive paths added. Candidate inspection and stop
  groups separate, shared foundations counted once.
- Nits: approved requirements bytes stay unchanged with status supersession linked;
  random-ID uniqueness explicitly probabilistic; missing engine exit stays unknown.

Revised estimates are production1600–2400 and tests2600–3800 incremental final
lines; product docs counted as production, these development docs excluded.
Six candidate engineering groups are not an approved delivery inventory. Formal
implementation-plan.md/slices.json remain gated by complete HLD approval.

## Round 2 response: pending owner decisions

Report: [opus-followup-round-2.md](opus-followup-round-2.md).
R2-1 and R2-2 remain open; HLD now contains concrete, explicitly unadopted
proposals for an acknowledged exact-run abandonment exception and existing
settings-only reuse/rebind. Neither is hidden inside an engineering fix. The
abandonment proposal changes approved ownership protection; the build route
changes digest/generation behavior and may cancel waiting runs. No new scope or
requirements exception is accepted. Original owner1a/2a/3b decisions stand.

Author corrections awaiting follow-up:
- R2-3: history terminal-only; active/admitting observations come from live
  ownership. Remove per-phase projections and launch dependence on history writes.
- R2-4: settled_at uses the same effective retention clock as eviction.
- R2-5: admission recovery retains existing2s total cleanup budget with deferral
  and possible forced termination; normal completion gets30s after execution,
  including lock wait/cleanup/publication. Graceful waits fit the parent budget.
- R2-6: group3 explicitly owns config.go interrupt/attach-error stop and cleanup
  hooks; capture-before-removal must cover them too.
- R2-7: under-lock non-mutating lease probe drives orphaned status in all formats.
- R2-8: proposed256 protected cap explicitly includes waiting ordinary calls and
  is a compatibility change requiring complete HLD acceptance.

Source-check limitation on R2-1 suggestions: boot-session change alone is not yet
proven to settle an in-flight daemon request on every supported endpoint; keep
that as engineering proof work, not a policy choice to ask the owner to certify.
A received, verifiable daemon rejection can be definitive, while docker CLI125
and arbitrary stderr cannot. The source confirms the simpler rebind path exists;
its changed lock/generation consequence still needs owner clarification.

## Round 3 request: owner-approved amendment applied

R2-1: selected exact-run acknowledged abandonment. Governing requirements now
include the explicit management-retirement exception, preserved unknowns, bounded
unverified terminal evidence, no implicit force/convenience path, slot release
and teardown. HLD defines eligibility, CLI/result, budget and durable intent →
terminal evidence → ownership retirement. New scope is counted in group5.
This changes management state; it is not a resource-cleanup truth fix.

R2-2: selected no image rebuild through CurrentBuildMatches plus existing
rebindCurrentBuildLockV1, preserving the single full-content BlueprintDigest.
Remove dual-digest/unchanged-generation architecture. Queued retry consequence
is accepted. Shrink group1; preserve independent reuse restrictions and all
identity-policy/admission checks.

R2-3 through R2-8 remain as corrected. Revised size totals1700–2500 production
and2750–4000 tests. The old requirements stamp is explicitly stale; do not infer
whole-HLD approval or a new stamp from the prior reviews. Requested affected
review includes the exact amended requirements, HLD and engineering sketch.

## Successor round-3 correction coverage

All corrections are design/representation changes; runtime behavior remains
unimplemented. R3-1 uses lock-free exact engine exit capture followed by bounded
cleanup, with native result preserved on pure budget deferral. Test a successful
run exiting while build holds the lock beyond30s; retain resource/ownership and
recover its terminal publication later. Real integrity/output failures still fail.
R3-2 needs no production reuse-predicate change; add application-tool and actual
stage/build flow coverage. R3-3 scopes shared helper changes by ordinary-app kind
and includes current_shell_run.go plus regression. R3-4 unavailable abandon
history is epistemic uncertainty, not evidence that retirement never occurred;
include limit0 and lost-response tests.

R3-5 remains an explicit limitation, without expanding abandonment: permanently
unreachable pinned endpoints can block teardown until restoration or separately
authorized manual recovery outside Reploy. A foreign planned-name collision
likewise needs its own operator authority. No automatic force/forget workaround.
R3-6 audits all whole-queue predicates including commitLiveRunQueuePathV1
emptiness, commitRemovalQueueLockedV1, retained lease sets, validation and dedup.
R3-7 committed abandon-intent repair never performs engine control, even after
a delayed create appears. R3-8 bounds the entire force/drain resource-settlement
phase at30s, not30s times target count; explicit workload wait remains separate.
R3-9 discloses ordinary create errors can require explicit abandonment absent a
provable daemon rejection classifier. R3-10 adds managed to inspect, read-only
planned-name discovery with label checks, not-needed cancellation eviction,
Linux arm64 optional-Docker evidence and correct successor-review status.

The author keeps R3-5 within the existing exception; no owner question or widening
is proposed. These corrections preserve amended requirements bytes. Whole-HLD
acceptance must disclose normal completion budget deferral and ordinary create
failure/manual-abandonment compatibility, per the reviewer's recommendation.

## Targeted R4 corrections

Report: opus-successor-followup-round-4.md. No new owner decisions.
R4-1: plan step7 now matches the HLD: execution-owner interruption sends exact-ID
stop and captures without the deployment lock, then records under the bounded
completion/deferral path. Durable pre-control intent remains for other actors.
R4-2: shared force/drain budget divides graceful allowance fairly, reserves its
final half for forced cleanup/verification/publication, commits each completed
target so retry advances, and discloses shorter grace/refusal as whole-HLD
compatibility behavior. No new scheduler or lifecycle registry.
R4-3: retain existing attach-derived CLI code with warning when engine exit is
unobserved, without labelling it a known workload result. Engine wins on a
verified disagreement, warning included. Non-timeout engine removal failures
remain Reploy errors; pure budget deferral warns. Existing cancellation and real
launch/integrity/output failures retain their error meaning.
Nits: client-lease-lost is explicitly lease loss, not crash proof; an owner can
release after deferred publication. More specific completion-deferred is stored
when possible. Group1 says stage -> build reuse/install transfer; group3 now
explicitly owns current_shell_run.go and its regression.
All fixes are unimplemented design/representation corrections. Totals and
amended requirements bytes remain unchanged. Requested reviewer action is the
targeted re-check recommended in its round4 report, not a reset full round.
