# Whole-HLD approval summary (approved)

Exact HLD: d422a99f975ffe51db76cb4259a3a140ba7af79f7d036958adbcf2a2f951f967
Requirements: 8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5

Portable ordinary-app recovery using existing queue/locks/engine authority.
CLI: app --run-id-file FILE; runs list [--all]; runs inspect ID; runs stop ID;
runs abandon ID --acknowledge-unverified. Existing --dir remains; observations
and control support text/JSON, with total10s list/inspect and30s stop/abandon
request defaults. Caller ID files are exclusive, durable before launch and
caller-retained; reusing the file refuses another launch even after history
eviction. A new intended/resumed invocation uses a fresh file.

Per-deployment terminal history defaults100, no default age; limit0..1000 and
optional max_age, including deliberately abandoned-unverified records. Proposed
256 protected ordinary-invocation cap includes waiting entries. Reads do not
recover/prune. Lost owners recover on next mutating operation. Container engine
exit is captured before removal; unobserved native exit remains unknown while
the CLI can retain its attach-derived compatibility code with warning. Pure
completion-budget deferral preserves native result. Force/drain resource
settlement shares30s fairly; shorter grace or refused teardown/restart is possible.

Abandon explicitly releases only eligible absent uncertain-create management; it
never verifies cleanup. Ambiguous ordinary create errors can require that step.
A permanently unreachable original endpoint can still block teardown. No widened
forget/force bypass. Settings use existing stage->build reuse/rebind where
eligible; generation can change and queued work can need retry. Existing tool/
identity-policy/cache restrictions can still force image rebuild. Shell behavior
and mapped-execution guards stay scoped to existing authority.

Engineering estimate1700–2500 production /2750–4000 tests, six provisional groups;
formal implementation plan/inventory still follows accepted HLD. Static Opus
review is clean; no runtime behavior is proven. Approval sought is design only.

Owner approval: “yes. approved.” See approval-record.md for exact identities and
limits. Reviewed target bytes were not changed by recording this approval.
