# Successor follow-up review, round 4: ordinary app-run recovery design

**Verdict: revise (minor).** R3-1 through R3-10 are all resolved as design or
representation fixes, with no owner decision reopened and no widening of
abandonment. Three small new findings remain (R4-1 to R4-3). Each is a sentence
or two of contract text. None changes direction or needs an owner decision. A
targeted re-check is enough; another full round is not needed.

## Reviewer identity and limits

- Same successor reviewer conversation as
  [opus-successor-round-3.md](opus-successor-round-3.md). The owner authorized
  this successor role. It is not continuity with the original retained reviewer.
- Model metadata available to me: `claude-opus-5-5` (Opus 5.5), from the session
  environment. The session exposes a reasoning-effort parameter value of 15, with
  no documented named level. The caller reports "Opus5.5/High/Auto confirmed
  through T3". I cannot observe T3's settings, so I record only what my own
  metadata shows.
- Method: read-only static review of the full revised documents, the final R3
  section of `opus-correction-record.md`, and the Go source at the checkout
  baseline (`e84d2fa35acf`). No containers, credentials, installation, runtime
  probes or subagents. This report is my only write. My round-3 report was not
  modified (SHA256 `fa1a862bca6293f591db19edc5c7dbe82de76e8d7697566188ef1a2649ecf140`).
- This is a design review only. It does not approve the whole HLD, approve
  implementation or an implementation plan, or show runtime behavior.

## Exact targets (verified before and after this review)

| File (relative to `docs/plans/app-run-recovery`) | SHA256 |
| --- | --- |
| `requirements.md` (unchanged) | `8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5` |
| `high-level-design.md` | `77f8dd8094f88b6497f52856c13ac7b3d1b35e46f4c5bdb420d6b55b7e5ae1af` |
| `engineering-plan.md` | `9ac62e710ad1a28bceb49b69d473f60a99361cec4da39ff6860e51c8a3f6bb4d` |

## R3 dispositions

"Design fix" means the contract now states feasible behavior, still
unimplemented. "Representation fix" means the documents state a limitation
honestly and the limitation itself remains. Neither is runtime proof.

| ID | Disposition | Final-context check |
| --- | --- | --- |
| R3-1 | Design fix | HLD 114–126: exact-ID engine capture without the lock, then a 30s total for lock, publication, removal and verification. Removal waits until facts are durable. Pure budget deferral keeps the exited resource and ownership and returns the engine-verified exit with a warning. Integrity, identity and output failures stay errors. Plan step 7 and group 3 match. A build-lock contention test is added (plan 195–196). This fits the source: build holds the lock for its whole run (`provider_build_run.go:155`), and today's completion waits for the lock without limit (`live_run_container.go:282`). Remaining edges: R4-1 and R4-3. |
| R3-2 | Design fix | HLD 325–342 and plan 125–137 keep the equality predicate unchanged, keep Settings out of derived inputs, and test the real stage → build → reuse → rebind flow. All non-reuse classes are named, including application tools. Effective state is `state.Blueprint` after stage, staleness lasts until build, and installed deployments update through install. This matches `desired_state.go:189-223`, `build_request_load.go:51,99`, `current_build.go:84,110` and `provider_build_prepare.go:208,295-347`. |
| R3-3 | Design fix | HLD 128–132 and plan 79–83 scope the changes to `LiveRunKindAppV1` in the shared helpers, name `current_shell_run.go`, and add a shell regression test. Nit: the group 3 ownership and completion text (plan 172) still omits `current_shell_run.go` and the shell regression. |
| R3-4 | Representation fix | HLD 449–455: unavailable history proves neither retirement nor its absence. Coverage metadata is returned. Idempotency is limited by retention, `limit: 0` can erase the record at once, and the stop/abandon exit asymmetry is explained. |
| R3-5 | Representation fix (limitation kept, no widening) | HLD 378–386 documents the unreachable-endpoint teardown block and the foreign planned-name collision as manual operator limits. No automatic forget. No owner question is raised, which is consistent with my round-3 recommendation. |
| R3-6 | Design fix | Plan group 2 (line 171) requires every whole-queue emptiness, removal, lease-retention, validation and dedup predicate to include the new array, with a fault test. The correction record names `commitLiveRunQueuePathV1` and `commitRemovalQueueLockedV1`. |
| R3-7 | Design fix | HLD 436–439 and plan 143–146: repair of a committed abandon intent only publishes and retires. It does no engine probe, stop or removal, and that rule overrides uncertain-create recovery. |
| R3-8 | Design fix, with a compatibility edge | HLD 298–304 and plan group 5 bound the whole settlement phase at 30s total for all targets. The budget is not reset per target or per call. Ownership is retained and destructive advance is refused on expiry, and the explicit workload wait is separate. See R4-2. |
| R3-9 | Representation fix | HLD 468–475 and plan 197–198 disclose that ordinary dispatched create failures can need manual acknowledged abandonment, including for unflagged calls. Pre-dispatch binding failure is still definitive. This is listed for whole-HLD acceptance. |
| R3-10 | Design or representation fix | `managed` is in `run-inspect-v1` (HLD 204). Read-only planned-name discovery with label checks is specified (HLD 185–188). Eviction covers `verified-absent` and `not-needed` (HLD 354–355). The linux-arm64 Docker-optional limit is stated (HLD 394–396, plan 204–207). Status lines are corrected. |

Earlier IDs (M1–M7, m1–m8, R2-1 to R2-8) keep their round-3 dispositions. No
revision reopened or weakened them.

## New findings

### R4-1 (minor; plan contradicts HLD and risks a Ctrl-C regression)

- **References:**
  - Plan step 7 (lines 52–53): "On interruption, persist intervention and pending cleanup before stop/force removal."
  - HLD 146–151: durable intent before engine side effects is required for stop, recovery and control force/drain. The owner's own `config.go` interrupt hook must "stop, inspect and record before" removal.
- **Source:**
  - Today the interrupt path stops the container by name without the deployment lock (`config.go:214-226,264-283`). The app run released the lock for attached execution (`live_run_container.go:102`).
  - Persisting before the stop would need that lock.
- **Scenario:**
  1. A build holds the deployment lock for minutes.
  2. The user presses Ctrl-C on a running app.
  3. If the plan's order is implemented, the stop cannot be dispatched until the lock is free. Signal forwarding is delayed, which conflicts with plan step 6 ("Preserve … signal forwarding") and requirement 4.
- **Smallest fix:** align plan step 7 with the HLD.
  - The owning client's interrupt does its graceful engine stop (exact ID, no lock) and the lock-free capture first.
  - It records the result under the same 30s completion budget and deferral rule as R3-1, then removes.
  - Durable intent before side effects applies to other actors: `runs stop`, recovery and force/drain.
  - The owner's own interrupt cause is fixed by the owner when it records. No other writer can claim a natural exit first, because a stop by another actor writes its intent first.

### R4-2 (minor; compatibility of the total force/drain budget)

- **References:** HLD 146–148 and 298–304.
- **Source:**
  - `stopActiveLiveRunsForControlV1` (`control_admission_modes.go:240-277`) stops active runs one after another with `docker container stop` (`config.go:343-344`). Each gets the engine's default grace, typically 10s.
  - Today a force operation with 4 or more runs that ignore SIGTERM completes in about 40s or more.
- **Scenario:**
  1. Under a 30s total with sequential, truncated grace, later targets get no grace and are force-removed.
  2. If engine calls are slow, the phase expires and `uninstall --force` or `restart` now refuses, where it used to succeed.

  Both are behavior changes from today that the documents do not state.
- **Smallest fix:** state one rule.
  - Send the graceful stops to all targets concurrently, or split the grace fairly and reserve enough of the budget for forced removal and verification of every target.
  - Commit each target's settlement as soon as it completes, so a refused retry continues from there instead of restarting.
  - List any loss of grace for later targets under whole-HLD acceptance.

### R4-3 (minor; the CLI exit status is unspecified when the engine exit is not observed)

- **References:** HLD 103–108 and 120–126.
- **Source:** today `reploy app` takes its process exit code from the attach CLI's `exec.ExitError` (`cli/cli.go:1094-1101`, `externalCommandExitCode` at `cli/control.go:370-378`). The new contract returns "the verified engine workload exit result" and keeps an unverified exit unknown. It does not say what the process exits with when the lock-free inspect fails, for example after an engine timeout or after a concurrent `runs stop` removed the container.
- **Scenario:** the workload exits 3. The engine inspect then times out on a slow Docker Desktop. Depending on the implementation, the client reports either a Reploy error or 3. Today it reports 3.
- **Smallest fix:** keep the existing attach-derived process exit code as the compatibility value when the engine exit is unobserved. Emit a warning, and record `exit_source: unobserved` in the structured result. When both values exist and disagree, use the engine value and warn. Also say whether a non-timeout engine *removal* error is deferral-with-warning or a Reploy error. Today a removal error is an error (`temporaryContainerCleanupFailureV1`). Either choice is acceptable if it is stated.

### R4 nits

- A deferred completion and a client lost after exit leave the same durable state. Recovery records `client-lease-lost` for both. Note that this reason then means only that the owner released before publication. Alternatively, persist a `completion-deferred` reason when the lock is eventually obtained.
- Plan group 1's completion text says "settings-only stage/install reuse the build". Stage never builds (`desired_state_stage.go:29`). Say "stage → build reuses; install transfers".
- Plan group 3's ownership list (line 172) should include `current_shell_run.go` and the shell regression test, as the integration list (line 79) already does.

## Sizing credibility

- The groups add up correctly: production 120+420+450+220+490+0 = 1,700 and
  160+600+630+330+740+40 = 2,500; tests 2,750 and 4,000.
- Moving lines from group 1 to group 3 matches the removed predicate work and
  the added lock-free capture, deferral and kind scoping.
- R4-1 to R4-3 fit inside the existing group 3 and group 5 ranges.
- The totals stay credible as provisional estimates. They are not measurements.

## Decisions

- No owner decision is needed or reopened.
- R4-1 to R4-3 and the nits are revisions for the author. R4-2 and the R4-3
  exit-code rule belong with the compatibility disclosures already listed for
  whole-HLD acceptance.

## Evidence limits

- The evidence is static reading of the documents and the source at the checkout
  baseline. Line numbers refer to that checkout.
- I did not run tests, builds, Docker or native hosts. I did not observe lock
  contention, signal timing, daemon behavior or filesystem durability.
- Every disposition here is a design or representation result. No runtime truth
  is established.
