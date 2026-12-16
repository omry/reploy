# Successor targeted re-check: R4-1, R4-2, R4-3 and R4 nits

**Verdict: clean.** R4-1, R4-2, R4-3 and the four R4 nits are resolved as
design or representation fixes. I found no direct regression and no remaining
contradictory rule. Two optional wording notes follow; neither needs another
review. This is not whole-HLD approval and does not show runtime behavior.

## Scope, identity and limits

- This is the targeted re-check recommended in
  [opus-successor-followup-round-4.md](opus-successor-followup-round-4.md), in
  the same successor-reviewer conversation. It is not a full review pass, and no
  new round allowance is used.
- Scope: only the changed paragraphs and nearby context.
  - HLD 100–180 and 315–337.
  - Plan step 7 and groups 1, 3 and 5.
  - The final "Targeted R4 corrections" section of `opus-correction-record.md`.
  - A grep of both documents for leftover rules that contradict the fixes.
- Model metadata available to me: `claude-opus-5-5` (Opus 5.5). The session
  exposes a reasoning-effort parameter value of 15, with no documented named
  level. I cannot observe T3's runtime settings.
- Read-only static review. No containers, credentials, runtime probes or
  subagents. This file is my only write. Earlier reports are unchanged:
  - round 3: `fa1a862bca6293f591db19edc5c7dbe82de76e8d7697566188ef1a2649ecf140`
  - round 4: `c9bf2d172b8e28b85ede08a73ccb502c60f2217ba190784a356b16870e728240`

## Exact targets (verified before and after)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `requirements.md` (unchanged) | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` | `d422a99f975ffe51db76cb4259a3a140ba7af79f7d036958adbcf2a2f951f967` |
| `engineering-plan.md` | `6d9cea23615d69cb162c29c7ca5c7eda848cbc7aa4b0aa44258ca213f2dece76` |

## Dispositions

| ID | Disposition | Check |
| --- | --- | --- |
| R4-1 | Design fix | See R4-1 below. |
| R4-2 | Design fix plus disclosed compatibility change | See R4-2 below. |
| R4-3 | Design fix | See R4-3 below. |
| Nit: `client-lease-lost` meaning | Representation fix | HLD 155–158: the reason proves lease loss only. It includes an owner that returned after deferral, and it is not proof of a crash. |
| Nit: `completion-deferred` | Design fix | HLD 157–158 persists it when a lock acquisition allows. In practice this is the case where the lock was obtained but engine cleanup ran out of budget. Pure lock-contention deferral correctly falls back to the limited `client-lease-lost` meaning. |
| Nit: stage → build / install | Representation fix | Group 1 (plan 175) now says "eligible settings-only stage → build reuses the image and install transfers it". This matches `desired_state_stage.go:29`. |
| Nit: group 3 owns the shell | Representation fix | Group 3 (plan 177) owns `current_shell_run.go` and the current-shell regression, and its completion check covers shell `--rm` and cleanup compatibility. |

### R4-1 (design fix)

- HLD 137–143 and plan step 7 (lines 51–63) now agree:
  1. The owning client's interrupt sends the exact-ID graceful stop and captures
     facts without the lock.
  2. It then records within the 30s completion budget and deferral rule.
  3. It removes the container only after that record.
- The intent-before-side-effects rule (HLD 167) is limited to other actors.
- If the owner dies before recording, the HLD forbids inventing a durable
  intervention cause.
- The group 3 completion check requires that the interrupt never waits for the
  build lock before sending the stop.
- The `config.go` hook order (HLD 171–172: stop, inspect, record, remove)
  matches.
- A grep finds no remaining "persist intervention before stop" rule.

### R4-2 (design fix plus disclosed compatibility change)

- HLD 321–335 and group 5 set one 30s total for the whole settlement phase.
- The final half of the remaining budget is reserved for forced removal,
  verification and publication.
- The graceful allowance is split fairly among the remaining targets, capped by
  each target's own grace.
- Each target's progress is committed as it finishes, so a retry skips
  completed targets.
- There is no reset per call or per target, and no new scheduler or registry.
- Shorter grace, and a possible `restart` or `uninstall --force` refusal, are
  disclosed for whole-HLD acceptance.
- This is consistent with the general stop rule at HLD 167–169 and with the
  earlier statement that settlement never discards ownership.

### R4-3 (design fix)

- HLD 128–135 and plan step 7: when the engine exit is not observed, the process
  keeps the existing attach-derived exit code, with a warning. The structured
  result shows `exit_code:null` and `exit_source:unobserved`, and
  `client_exit_code` holds the compatibility value.
- A verified engine value wins on disagreement, with a warning.
- A non-timeout removal failure is still a Reploy error, as today. Only pure
  completion-budget deferral produces a warning.
- Existing cancellation (130) and launch, integrity and output errors keep their
  meaning.
- This matches today's mapping through `externalCommandExitCode`
  (`cli/cli.go:1094-1101`, `cli/control.go:370-378`).
- It is consistent with HLD 122–126, which keeps unknown exits unknown and does
  not downgrade integrity or output failures.

## Optional wording notes (no finding)

1. HLD 165–166 says interrupt cleanup truncates graceful waiting to fit "its own
   remaining budget". The 30s completion budget starts only after attached
   execution ends (HLD 117–118). So the interrupt's graceful phase is bounded by
   the existing fixed 30s native-stop bound (`config.go:276`). Saying so would
   remove the ambiguity. Behavior does not change.
2. Suppose the owner dies after sending its graceful stop but before recording.
   Recovery then sees an exited container with no intent. The documents already
   say a stopped run's engine code does not mean natural task completion
   (HLD 233–235). A short note that this case is reported as an engine exit
   under `client-lease-lost`, without claiming natural completion, would make
   that explicit.

## Estimates and decisions

- Totals are unchanged: 1,700–2,500 production and 2,750–4,000 test lines. The
  group ranges still add up to them.
- No owner decision was reopened, and abandonment is not widened.

## Evidence limits

- The evidence is static reading of the changed paragraphs, nearby context and
  the cited source at the checkout baseline.
- I did not repeat a full review, and I did not run tests, Docker or native hosts.
- All dispositions are design or representation results. Nothing is implemented
  or proven at runtime.
