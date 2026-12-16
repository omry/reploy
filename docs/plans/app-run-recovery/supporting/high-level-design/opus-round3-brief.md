# Retained Opus round-3 review brief

Continue the existing Opus reviewer conversation; do not launch a replacement.
This brief was NOT delivered: T3 refused the send because the retained reviewer
runs full-access/default above this caller's auto/default runtime limit. No task
or child run was created. Preserve clientRequestId
`reploy-app-run-recovery-opus-followup-20261210-02` for the same retry.

Checkout: a local design checkout
Design directory: docs/plans/app-run-recovery

Review exact targets, verifying hashes before/after:
- requirements.md: 8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5
- high-level-design.md: 2c18f7bb55a53396bd06388555871cea0f2d020abceb03f40c426876787b1d20
- engineering-plan.md: 84b55e441df470dc449af035ded4669bca176078b877f92c6f8b9be5f02e3cf2

Owner approved both round-2 recommendations: acknowledged exact-run management
retirement with cleanup still unverified, and settings-only image reuse/rebind
allowing lock/generation changes and queued invocation retry. Read requirements
amendment approval, owner decisions and correction record. The old requirements
sidecar is explicitly stale and does not attest the amended bytes.

Check original findings and R2-1 through R2-8 against actual current source and
final context. Assess abandonment eligibility, explicit acknowledgement, durable
intent -> terminal evidence -> management retirement, unknowns preserved, capacity
and teardown release, no implicit force/convenience action, same bounded terminal
history retention and no false cleanup success. Check settings use one full-content
BlueprintDigest and existing CurrentBuildMatches/rebindCurrentBuildLockV1 with
other reuse restrictions intact. Boot-session change is not assumed universal
daemon-settlement proof; verifiable daemon rejection may be definitive but CLI125
or stderr alone is not. Review terminal-only history, consistent clock, existing2s
admission recovery/30s completion budgets, interrupt capture-before-removal,
orphaned plain-text status and explicit proposed256 waiting/active cap.

Revised estimates: production1700–2500, tests2750–4000 incremental final nonblank
physical lines excluding comment-only lines. Group1 shrinks for reuse/rebind;
group5 adds abandonment and fault tests. Formal LLD/inventory remain gated by
whole-HLD approval; do not demand LLD-only detail as HLD contract decisions.

You own only NEW supporting/high-level-design/opus-followup-round-3.md. Do not
fix/edit the target documents or source. No subagents, containers, credentials or
runtime probes. Other work can be present; do not revert it. Give a concise
verdict, retained finding IDs/dispositions, any new findings or real owner
questions, exact identities and limits. Distinguish design/representation fixes
from unimplemented runtime truth. Save the report and return its identity.
