# Detailed-plan targeted re-check: L10–L14 (R2-1..R2-5)

**Verdict: clean.** L10–L14 are resolved in the actual plan text and in matching
`slices.json` acceptance lines, as design fixes. I found no direct regression,
no public-schema change and no new owner decision. One optional wording nit
follows; it does not need another review.

## Reviewer identity, scope and limits

- **Reviewer:** the same retained reviewer conversation as
  `opus-lld-review-round-1.md` (`72a6ef2b…`) and `opus-lld-followup-round-2.md`
  (`a1ec0d43…`). Both are unchanged. This is an independent re-check that keeps
  that context. It is not a blind fresh pass, and it does not replace any formal
  gate.
- **Model metadata:** `claude-opus-5-5` (Opus 5.5), from the session
  environment. The session exposes a numeric reasoning-effort parameter of 15
  and no named level. I do not infer a named effort.
- **Scope:** targeted only. I read:
  - the changed plan paragraphs (lines 64–86, 120–132, 228–300) and nearby text;
  - the appended "Follow-up L10–L14" section of `correction-record.md`;
  - the affected `slices.json` acceptance lines.
- **Not done:** no containers, credentials, runtime tests, probes, subagents,
  commits, or edits to targets, source or earlier reports. This file is my only
  write.
- **Classification:** all dispositions are design (specification) fixes.
  Daemon-ID stability, file publication and native behavior remain unproven
  until delivery qualification.

## Exact targets (verified before and after)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `implementation-plan.md` | `e52bbc81df6a688824f6bb5c7d8e2ce0f082b983c1a1268fa80b83bf842a137a` |
| `slices.json` | `506d804f6d685d8ecee678dcfe4a19ebe18417ec8db37f123a31174153b0b0ce` |
| `requirements.md` (authority, unchanged) | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` (authority, unchanged) | `d422a99f975ffe51db76cb4259a3a140ba7af79f7d036958adbcf2a2f951f967` |
| `overview.md` (unchanged) | `e4c66fdbe8466cf17213983f48e7558503d1e64257e70327d469936d35508747` |
| `supporting/implementation-plan/correction-record.md` | `885476b5bf9185da73cf1f246a4d42759ffe5e0787593089760d1bea64701ce6` |

The plan's front matter records the inventory hash `506d804f…`, which matches
`slices.json`. Per-slice ranges and the totals (1,700–2,500 / 2,750–4,000) are
unchanged, and `overview.md` still matches them.

## Dispositions

| Finding / register | Disposition | Evidence in actual text |
| --- | --- | --- |
| L10 / R2-1 | Design fix | See L10 below. |
| L11 / R2-2 | Design fix | See L11 below. |
| L12 / R2-3 | Design fix plus a qualification condition | See L12 below. |
| L13 / R2-4 | Design fix | See L13 below. |
| L14 / R2-5 | Design fix | See L14 below. |
| General engine-call wording | Representation fix | Plan 66–67 now says inspect, start, stop and remove are deadline-aware, while create keeps the explicit caller-cancellable limitation. This matches plan 278–282 and removes the earlier "bounded create" overclaim. |

### L10 / R2-1

Plan 81–86 states two separate guards:

- Modern `Runs` rows leave `LiveRunV1.Container` empty.
- `RecoverLiveRunQueueV1` skips legacy `Cleanup` synthesis for any ID that has a
  modern app owner, even if a scheduling row with a name is read.

There is a fault case for owner death after create and after scheduling
removal: the queue stays valid, exact modern recovery still works, and no
name-based `Cleanup` row is created. Slice 2's acceptance says the same.
Together these close the trap at `deploy/live_run_queue_file.go:526-534`
against the cross-array rule at plan 78–80.

### L11 / R2-2

- Plan 245–248: inspect brackets its engine observations with daemon-ID queries
  after releasing the snapshot lock.
- A mismatch or unavailable identity yields `mismatch` or `unknown` with the
  existing `ownership-mismatch` / `engine-unreachable` reasons, never absence
  from another daemon.
- List stays metadata-only.
- Slice 4 has a matching acceptance line.
- `mismatch` and `unknown` are existing HLD `container_state` values, so the
  public schema does not change.

### L12 / R2-3

- **Granularity (plan 240–244):**
  - one query per endpoint before the first engine action in a request or phase;
  - one query before each commit batch;
  - reuse only within the request, with no cross-request cache;
  - shared deadlines, and the 2s and 30s budgets are not enlarged.
- **No-ID refusal (plan 254–258):** the new pre-create refusal when no daemon ID
  is available is documented and qualified on the supported Docker Engine and
  Desktop paths. An empty or unstable ID on a supported path returns to the
  affected HLD gate before dependent delivery. It is not a pre-accepted gap.
- Slice 6 acceptance says the same.

### L13 / R2-4

- Plan 271–274: the discovery and settlement attempt uses
  `context.WithTimeout(context.WithoutCancel(caller), 2s)` with one absolute
  deadline, even after Ctrl-C.
- This follows the existing detach pattern (`live_run_container.go:95`).
- Slice 3 has the case "Ctrl-C during create after the daemon actually created
  the container".

### L14 / R2-5

- Plan 124–127: an engine exit outside 0..255 is recorded as unobserved, with a
  null public exit, `exit_source: unobserved` and the existing `exit-unobserved`
  reason. It is not treated as a malformed record or blocked ownership.
- Slice 3 has a matching acceptance line.

## Regression and contradiction scan

- **Bracket rule:** the identity bracket for control and absence (plan 234–239)
  and the granularity rule (240–244) agree. Per-commit-batch queries fit the
  per-target commits in force/drain and the 2s recovery and discovery budgets.
  Expiry keeps the state unresolved.
- **L10 against earlier fixes:** the L10 guards do not conflict with the round-1
  L5 rule. They make it safe.
- **Other areas:** no change to transactions, abandonment, completion or
  interrupt, reads, stop, force/drain or teardown rules was found. Public
  schemas and HLD reason codes are unchanged. Owner decisions are preserved,
  and abandonment is not widened.

## Optional nit (no finding)

Plan 244 says "never … query info for each inspect call". Plan 245 then has
read-only `runs inspect` bracket with identity queries. Both rules are
consistent if "inspect call" means each engine `inspect` invocation within one
request. Saying "each engine inspect invocation within a request" would remove
the ambiguity.

## Evidence limits

- The evidence is static reading of the changed text and acceptance lines at
  baseline `e84d2fa35acf`.
- I observed no engine, native host or runtime behavior.
- This re-check does not approve the detailed plan or authorize
  implementation.
