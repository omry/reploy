# Requirements synthesis

Normal journey: caller launches an ordinary app under existing Reploy admission,
receives/retains an invocation identity, inspects independent lifecycle facts after
client loss, explicitly stops/reconciles when needed, and checks actual settlement/
cleanup. Completed clean metadata joins deployment-local recent history; running/
unknown/cleanup-pending ownership remains protected from eviction. Consumer output,
workspace, history/session/auth state and task policy remain under their own owner.

The owner selected portable Reploy scope and history settings:
`environment.settings.run_history.limit` defaults to 100; optional `max_age`
ships with it and has no age limit by default. `30d` is only an example.
No generic settings bag or relocation of existing blueprint keys is introduced.

Public API/record lifecycle remains to be drafted and explicitly accepted in HLD.
Finite engineering: safely retained caller-to-run binding before start, current
public read-only/stop delta, independently sourced nullable facts, portable atomic
records and lock/engine bounds, precise retention pruning/update/clock behavior,
and duplicate-key refusal after record eviction without an unbounded parallel
registry. The last point is a genuine interaction to solve before a ready design,
not evidence for rejecting the owner's rolling-history choice by default.

Source reuse: ordinary app queue/lease/generation/container create/record/start/
complete and cleanup inventory; controlled-session incident receipts demonstrate
bounded records and explicit acknowledgment, but their retention policy is not
imported. Existing portable adapters and mapped refusal stay authoritative.

No runtime probes or code changes; no concrete API, storage format or new default
beyond selected history policy approved. One of at most three first-round material
questions consumed; remaining public choices await concrete HLD/source evidence.
