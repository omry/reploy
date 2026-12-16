# Ordinary app-run recovery

**Status:** lifecycle decisions and exact detailed plan/inventory approved.
The current HLD has an editorial consumer-neutral successor pending affected
verification; the historical current-checkout closure binds the preserved prior
bytes. See the generic-skills revision record (kept with the local sandbox design notes).
See the [approval record](supporting/implementation-plan/approval-record.md) and
[current review](supporting/implementation-plan/current-checkout-review.md).
No implementation has started.

Give each ordinary app invocation a durable ID, inspect it without effects and
stop/recover its exact owned container after client loss. Use the existing queue,
locks and engine helpers, with per-deployment recent terminal history. Callers
keep task policy and long-lived exports.

[Requirements](requirements.md) · [Current HLD](high-level-design.md) ·
[Detailed plan](implementation-plan.md) · [Slice inventory](slices.json)

Six ordered slices. Forecast: **1,700–2,500 production lines and 2,750–4,000 test
lines**, incremental final nonblank physical lines excluding comment-only lines.
Native-platform qualification is included; unavailable evidence stays pending.
The [source/estimate note](supporting/implementation-plan/source-and-estimates.md)
explains the limits.

<!-- slice-table:start -->
| Status | Slice ID | Short description | Production lines | Test lines |
| --- | --- | --- | ---: | ---: |
| ⏳ Pending | `reploy-app-run-recovery/1` | Add typed history settings and preserve image reuse | 120–160 | 240–340 |
| ⏳ Pending | `reploy-app-run-recovery/2` | Persist app ownership, terminal history and caller receipts | 420–600 | 590–830 |
| ⏳ Pending | `reploy-app-run-recovery/3` | Capture app lifecycle facts before cleanup and recover lost owners | 450–630 | 600–870 |
| ⏳ Pending | `reploy-app-run-recovery/4` | Expose read-only run observations and history listing | 220–330 | 350–510 |
| ⏳ Pending | `reploy-app-run-recovery/5` | Bound stop and abandonment across control and teardown | 490–740 | 600–850 |
| ⏳ Pending | `reploy-app-run-recovery/6` | Qualify complete recovery journeys and publish user guidance | 0–40 | 370–600 |
| | **Project total** | Current slices; replaced parents excluded. | **1,700–2,500** | **2,750–4,000** |
<!-- slice-table:end -->

Lifecycle design decisions remain finalized; the editorial HLD successor needs
affected verification. Native/runtime qualification belongs to delivery;
implementation needs separate authorization. Historical review identity failure
and its supported fresh-review resolution remain retained as evidence.
