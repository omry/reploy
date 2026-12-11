# Detailed-plan approval summary (approved)

The owner approved the exact plan and inventory below. See the
[approval record](approval-record.md). This summary's original question is retained
as provenance; current-checkout review qualification remains separately blocked.

The six-slice plan is reviewed clean, including the retained independent Opus
review and targeted re-check. Fourteen design findings are closed. Requirements
and HLD remain unchanged. Exact targets:

- Plan e52bbc81df6a688824f6bb5c7d8e2ce0f082b983c1a1268fa80b83bf842a137a.
- Inventory 506d804f6d685d8ecee678dcfe4a19ebe18417ec8db37f123a31174153b0b0ce.

| Order | Slice and purpose | Production lines | Test lines |
| --- | --- | ---: | ---: |
| 1 | Typed history settings; preserve eligible image reuse | 120–160 | 240–340 |
| 2 | Durable app ownership, terminal history and caller ID files | 420–600 | 590–830 |
| 3 | App lifecycle/result capture and lost-owner recovery | 450–630 | 600–870 |
| 4 | Read-only inspection and history listing | 220–330 | 350–510 |
| 5 | Bounded stop/abandon, force/drain and teardown protection | 490–740 | 600–850 |
| 6 | Complete/native recovery qualification and shipped guidance | 0–40 | 370–600 |
| Total | Ordered foundations before consumers; shared work counted once | 1700–2500 | 2750–4000 |

Units: incremental final delivered nonblank physical lines, excluding comment-only
lines. Shipped docs/config count as production, test helpers/integration drivers as
tests; development design docs/static fixtures/generated content are excluded.
Expect the upper half; native filesystem/locking/daemon-ID behavior is unproven
until delivery. Missing supported-host evidence needs a named later gap decision.
A supported engine with empty/unstable daemon ID returns to affected HLD decision.
Existing create can hold the deployment lock until completion/cancellation;
controls remain bounded and report uncertainty/refusal. No product work started.

Approval question: Approve this exact detailed plan and slice inventory as the
completed design? This approval does not start implementation.
