# Detailed-plan follow-up review, round 2

**Verdict: revise (minor).** All nine round-1 findings (L1–L9, register
R1-1..R1-9) are resolved in the actual plan and inventory text as design fixes.
No round-1 fix contradicts the approved HLD or a public schema.

The fixes introduce five small follow-on gaps (L10–L14, register R2-1..R2-5).
L10 can make every mutating operation fail if it is implemented literally.
Each fix is one to three sentences of plan text plus an acceptance line. No
owner decision is required, and a targeted re-check is enough.

## Reviewer identity, scope and limits

- **Reviewer:** the same retained reviewer conversation as
  `opus-lld-review-round-1.md`, which is unchanged (SHA256
  `72a6ef2bac4e96a1e968090cbfd1275606132ebb68b83a0f28a83a82caf10d6c`). This
  review keeps that context. It is not a blind fresh pass.
- **Model metadata:** `claude-opus-5-5` (Opus 5.5), from the session
  environment. The session exposes a numeric reasoning-effort parameter of 15
  and no named level. I do not infer a named effort.
- **Method:** read-only static reading of the full revised plan,
  `slices.json`, `correction-record.md` and `source-and-estimates.md`, plus
  targeted Go source at baseline `e84d2fa35acf`.
- **Not done:** no containers, credentials, runtime tests, probes, subagents,
  commits, or edits to targets, source or earlier reports. This file is my only
  write.
- **Classification:** every disposition below is a design (specification) fix.
  None is runtime truth. Native daemon-ID stability, filesystem publication and
  lock behavior remain unproven until delivery qualification.

## Exact targets (verified before and after)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `implementation-plan.md` | `cab118957a343d8c485e1fdffcb7fa327423795cdd9ff1e56d9eba896983617f` |
| `slices.json` | `90ff5673d5e85f068a6412544cb413c8a3ac6771bdb7971200ec86f87f7ae2e1` |
| `requirements.md` (authority, unchanged) | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` (authority, unchanged) | `d422a99f975ffe51db76cb4259a3a140ba7af79f7d036958adbcf2a2f951f967` |
| `overview.md` (unchanged; table matches the inventory) | `e4c66fdbe8466cf17213983f48e7558503d1e64257e70327d469936d35508747` |
| `supporting/implementation-plan/correction-record.md` | `141741baf9518db4e26f8baa2c1b0066ca70d5891575d9c8e2bbf941adfcc1f5` |
| `supporting/implementation-plan/source-and-estimates.md` | `430b5c5e7c7cfc89c54ba3dac4b70baa71662d9cad1b9787547222be33e5247f` |

The plan's front matter records the inventory hash `90ff5673…`, which matches
`slices.json`. Per-slice ranges and totals (1,700–2,500 production / 2,750–4,000
test) are unchanged, and `overview.md` agrees with them.

## Round-1 dispositions

| Round-1 / register | Disposition | Evidence in actual text |
| --- | --- | --- |
| L1 / R1-1 | Design fix | Plan 85–89, 156, 225–238 and 324–325, and slice 3. A bounded `docker info .ID` is persisted before create and compared before and after control and absence, including abandon eligibility. On a change or unavailable identity, absence stays unknown. Native stability qualification is required, and cloned or hostile endpoints are excluded. Follow-ons: L11, L12. |
| L2 / R1-2 | Design fix | Plan 117–126 and slice 2. Private fields use decimal strings and canonical UTC RFC3339. No numbers or `time.Time` reach `canonical.Marshal`. Public HLD integers and nulls are produced by conversion. Encoded-size checks run on actual bytes. This matches `canonical/canonical.go:37-38,171-174`. Nit in L14. |
| L3 / R1-3 | Design fix | Plan 55–63 and slice 5 use the exact HLD `run-abandon-v1`: `abandoned`/`none`, `management_released`, `cleanup_verified:false`, unavailable exits 1, and the text "abandoned; cleanup unverified". `runs stop` on an abandoned run stays `run-stop-v1` with `action: none`. This agrees with HLD 446–459. |
| L4 / R1-4 | Design fix | Plan 183–190 and slice 2 paths `desired_state_stage.go`, `provider_install_run.go` and `provider_install_backend.go`. Prune runs after the state commit under the destination lock. Failure warns and does not roll back. Source and destination histories stay independent. |
| L5 / R1-5 | Design fix | Plan 77–80 and slice 2: modern apps never create `Cleanup` rows, and a `Cleanup` row that duplicates an `AppInvocations` run ID is refused. Regression trap in L10. |
| L6 / R1-6 | Design fix | Plan 316–319 and slice 3: an owner-less exited container records the engine exit, `client-lease-lost` and `terminal_cause: null`. |
| L7 / R1-7 | Design fix (existing limitation kept explicitly) | Plan 251–262, slice 3 and slice 6 docs. One bounded 2s discovery and settlement attempt, with no start and no abandon. Uncertainty keeps the owner and the original error. Today's caller-cancellable create, with no fixed timeout while the lock is held, is documented and tested. Follow-on in L13. |
| L8 / R1-8 | Design fix | Plan 204–211 and slices 1 and 6: one or more unsigned integer-unit terms; each of `d`, `h`, `m`, `s` at most once, in descending order; examples `30d` and `1d12h`; total within 3650d. |
| L9 / R1-9 | Design fix | Plan 48–49: `AcquireExistingOperationLock` is the same exclusive lock, so readers serialize. |

## New findings

### L10 / R2-1 (minor; regression trap from the L5 fix). Recovery must not turn modern rows into `Cleanup` rows

- **Source:**
  - `recoverLiveRunQueuePathV1` turns every dead-owner `Runs` row that has a container name into a `Cleanup` row (`deploy/live_run_queue_file.go:526-534`), then validates the queue before commit (`:541-543`).
  - Today the app path records that name with `RecordLiveRunContainerV1` after create (`dockerdeploy/live_run_container.go:98`).
- **Scenario:**
  1. The implementation keeps calling `RecordLiveRunContainerV1` for modern runs, or keeps the name on the modern `Runs` row.
  2. The owner dies.
  3. The next mutator's `RecoverLiveRunQueueV1` synthesizes a `Cleanup` row for that run ID.
  4. The new cross-array rule (plan 78–80) rejects it, so queue validation fails.
  5. Every mutating operation in the deployment now fails, including `runs stop`, admission and uninstall.

  The plan says to "audit `RecoverLiveRunQueueV1`" (plan 141) but does not state this rule.
- **Smallest fix:** state that modern `Runs` rows never carry `LiveRunV1.Container`; the container identity lives only in `AppInvocations`. Also, or instead, state that recovery skips `Cleanup` synthesis for any run ID with an app owner. Add a slice 2 or 3 fault test: a dead modern owner recovers without creating a `Cleanup` row, and the queue stays valid.

### L11 / R2-2 (minor). Read-only inspect does not check daemon identity

- **References:**
  - Plan 227–232 applies the daemon-ID comparison to control, verified absence and abandon eligibility.
  - Plan 289–294 and slice 4 do not mention it for inspect.
  - HLD 184–192 says engine results are observations of the captured identity.
- **Scenario:** after the socket is switched to another engine, `runs inspect` queries the exact ID at the same endpoint and reports `container_state: absent` with `engine_reachable: yes`. Nothing is persisted, so no cleanup is falsely claimed. But the read-only observation presents another engine's answer as this run's state. Automated callers are told to trust that observation.
- **Smallest fix:** inspect performs the same bounded daemon-ID query after releasing the lock. On a mismatch or unavailable identity it reports `container_state: mismatch` or `unknown` with an existing reason (`ownership-mismatch` or `engine-unreachable`), never `absent`. Add this to slice 4's acceptance. List stays metadata-only.

### L12 / R2-3 (minor; possible public behavior change). Launch refusal when daemon identity is unavailable, and the cost of identity probes

- **References:** plan 225–227: "Failure before dispatch refuses launch with no create."
- **Problem:** this is a new pre-create refusal condition for ordinary `reploy app`. `docker info` reports an engine ID on Docker Engine and Docker Desktop. The endpoint check accepts any local `unix` or `npipe` socket (`docker_endpoint.go:175-186`). An engine reached that way that returns an empty or unstable ID would start refusing launches that work today. Plan 235–236 already says such engines get no verified-absence assurance by assumption.

  Separately, `/info` is a comparatively heavy daemon call. Bracketing "pre and post around each control sequence" per target fits awkwardly in the 2s recovery budget, the 2s L7 discovery budget, and the per-target commits within force/drain's 30s.
- **Smallest fix:**
  - Keep the refusal, because it is the honest choice. List it in shipped limitations and in slice 6 qualification as a compatibility condition.
  - If qualification finds a currently supported engine path with an empty or unstable ID, return to the HLD gate as `source-and-estimates.md` already requires. That is not an owner decision now.
  - Define the bracket granularity: one identity query before the first control on an endpoint within a request or phase, and one matching query before each commit batch, sharing the request deadline. Do not query per inspect call.

### L13 / R2-4 (minor). L7 discovery must not inherit a canceled context

- **References:** plan 251–262.
- **Source:** the create runs with the caller's signal-cancellable context (`live_run_container.go:81-96`, `config.go:135`). Today's abort path already detaches with `context.WithoutCancel` (`live_run_container.go:95`).
- **Scenario:**
  1. The user presses Ctrl-C while `docker create` is running. Ctrl-C is the most common cause of a dispatched-create error.
  2. If the 2s discovery is derived from the canceled context, it fails immediately.
  3. A container the daemon actually created is left uncertain. Then either recovery has to find it, or, if a read races the create and misses it, manual abandonment becomes possible.
- **Smallest fix:** state that the 2s discovery and settlement attempt uses a cancellation-detached context with its own absolute 2s deadline, like the existing abort cleanup. Add the case "Ctrl-C during create; container created" to slice 3's acceptance.

### L14 / R2-5 (nit). An engine exit outside 0..255

- **References:** plan 120.
- **Gap:** "Engine exit is 0..255" does not say what happens when the engine reports a value outside that range, for example from an unusual runtime.
- **Smallest fix:** treat it as unobserved (`exit_code: null`, `exit_source: unobserved`, bounded reason). Never treat it as record corruption that blocks the owner.

## Regression and contradiction scan

- **Public schemas:** `run-inspect-v1`, `runs-list-v1`, `run-stop-v1` and `run-abandon-v1` match HLD 202–244, 265–271 and 446–459. No new public field is introduced.
- **No conflict with:** stop's budget and publication allowance (plan 304–312), force/drain (332–338), teardown (340–347) or reads (289–302).
- **Codes and constraints:** the reason codes used (`ownership-mismatch`, `engine-unreachable`, `client-lease-lost`) are existing HLD codes. No owner decision was reopened, and abandonment is not widened.
- **Slice 2 ownership:** slice 2 now edits three `dockerdeploy` files, for prune integration only. The plan's statement that `internal/deploy` invokes no engine still holds, because these are `dockerdeploy` integration points.
- **Dependencies:** order 1 → 2 → 3 → 4/5 → 6 still works.

## Estimate credibility

The totals of 1,700–2,500 production and 2,750–4,000 test lines are still
credible, in the upper half.

| Item | Rough lines | Fits within |
| --- | --- | --- |
| L1 / L7 | 50–110 production | Slice 3; upper half of its range |
| L4 | 15–35 | Slice 2 |
| L10–L14 | 10–40 production, 40–90 tests | Slices 2–4 |

These are forecasts, not measurements.

## Owner decisions

None. L10–L14 apply the approved HLD and existing source conventions. L12
returns to the HLD gate only if delivery qualification finds an empty or
unstable daemon ID on a currently supported engine path.

## Evidence limits

- The evidence is static reading at baseline `e84d2fa35acf`. Line numbers refer
  to that checkout.
- I did not run any engine, test, native host or filesystem behavior.
- All results are design or specification findings. No runtime truth is
  established.
