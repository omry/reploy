# LLD correction record

All L1–L9 from Opus round 1 are accepted ordinary engineering corrections. The
requirements and HLD stay unchanged. There is no new owner decision or scope
change. These are design-specification corrections, not runtime truth fixes.

- L1: persist bounded engine daemon ID before create; compare around control and
  absence, including abandon eligibility; changed/unavailable identity preserves
  unknowns. Existing engine query, no new service. Native stability qualification
  remains explicit.
- L2: canonical decimal strings and UTC RFC3339 strings in private records;
  public numeric/null output stays HLD-compatible; existing resolved-blueprint
  JSON-in-string encoding remains.
- L3: exact HLD run-abandon-v1, action abandoned/none, management_released and
  cleanup_verified:false. Missing history exits1; stop remains its own schema.
- L4: slice2 owns shared prune hooks in desired_state_stage and provider install
  paths under held destination lock after state commit. Failure warns/retains
  history without reversing successful settings publication.
- L5: modern ownership alone retains pending cleanup; no modern Cleanup rows.
  Cross-array duplicate RunID refuses rather than exposing name-based control.
- L6: lost owner/exited engine without durable cause leaves terminal_cause null.
- L7: live create error gets one bounded2s discovery/settlement attempt with no
  start; uncertainty retains ownership and original error. Explicitly preserve
  current caller-cancellable create without a fixed timeout while lock is held;
  other operations honor their own deadlines. No new timeout policy assumed.
- L8: exact descending unique-unit compound duration grammar in acceptance/help.
- L9: existing non-creating operation lock is still exclusive.

The six slices and total ranges stay 1700–2500 production /2750–4000 tests in the
same final physical-line units. Reviewer assessed upper-half expectation; no
scope/test/platform obligation dropped. Before-fix exact files are retained in
external review evidence. Current target and inventory hashes are passed to the
same reviewer for complete affected-context verification. No runtime tests,
containers, credentials, product changes, commit, installation or rebase.

## Follow-up L10–L14

- L10/R2-1: modern Runs.Container is empty; queue recovery explicitly skips
  legacy Cleanup synthesis for modern owner IDs. Owner-death fault test required.
- L11/R2-2: inspect checks/brackets daemon identity after releasing snapshot lock;
  changed/unavailable engine gives mismatch/unknown, never another engine's absence.
- L12/R2-3: one pre-identity query per endpoint/request or phase, one matching
  query per commit batch; no per-inspect query or cross-request cache. Shared
  deadlines remain. Document/qualify no-ID launch refusal; return supported-path
  incompatibility to HLD only if evidence establishes it.
- L13/R2-4: create-error settlement uses cancellation-detached absolute2s context;
  Ctrl-C after actual create has an explicit acceptance check.
- L14/R2-5: out-of-range engine exit becomes unobserved, not corrupt ownership.

No owner choice, public schema or estimate changed. These remain design fixes,
with native/runtime truth deferred to delivery qualification.
