---
status: Active consumer; feedback evaluated, product gaps remain
updated: 2026-12-08
summary: Reliable, auditable sandbox command execution for Autosec security trials through the Secbox adapter; assess focused hotfixes first.
---

# Autosec

## Use case and status

Autosec uses Reploy for active automated security trials. Secbox is its sandbox
adapter, not a separate consumer. Each trial arm gets a Reploy environment with
pinned image/package inputs, read-only target and workflow mounts, and a writable
arm directory. Each command runs through `reploy app` in a transient container.
The agent orchestration remains outside that command container; this does not
establish containment of the whole agent.

The maintainer identified this as active work and asked that bounded hotfixes be
considered. The next action is to assess independently useful fixes, starting
with raw command output and an output-path overlap diagnostic. Record priority
and next actions in [the backlog](../BACKLOG.md). This entry tracks needs and
evaluated directions; proposed flags and schemas are not approved product APIs.
No implementation, release or consumer qualification is claimed here.

## Sources and evidence boundary

- [Original Secbox feedback, retained unchanged](supporting/autosec/2026-12-08-reploy-feedback.md),
  received and evaluated on 2026-12-08. The source was
  `~/.local/state/awd/security-workflow-integration/feedback/2026-12-08-reploy-feedback.md`.
- The Arbiter IMAP trial at
  `~/.local/state/awd/security-workflow-integration/trials/2026-12-08-arbiter-imap-4arm/`:
  `RESULTS.md` and `arms/*/sandbox-runs/*/{host,guest}-result.json`.
- The current adapter at
  `~/.local/state/awd/security-workflow-integration/trial-kit/secbox/secbox.py`,
  plus current Reploy source, backlog, future directions and open issues.
  These private paths are provenance references, not required repository files.

Read-only evaluation found 324 command receipts across four arms (140, 21, 150
and 13). Each had a guest result. Every recorded Reploy and wrapper exit code
matched the guest result, including 12 nonzero command exits. Median guest
duration was approximately 0.106 seconds. This supports command execution and
exit propagation in that trial, not sandbox containment or crash qualification.
No new container, failure-injection or performance probe was run for this record.

The trial report records host guard bypasses and container-writable files that
the host later executed. It also records subsequent replacement by Secbox v2,
which runs Bash in the sandbox and places host-trusted files outside the writable
arm mount. The current adapter confirms that layout; the original memo's
statement that Secbox *will* move those files is superseded. Do not describe the
trial as proving no sandbox failures. Broader v2 containment qualification remains
separate from the 324 recorded command results.

## Needs, evaluation and acceptance checks

### Raw command streams

Non-TTY app-command output receives line prefixes. Secbox removes them with a
regex, which cannot provide a general byte-preserving transport. The source
condition is the selected interactive/container-TTY mode, not simply whether
stdout is a terminal. Both stdout and stderr are affected.

Assess an explicit raw-output option as a focused hotfix. Preserve stream bytes,
separation and exit status; keep Reploy diagnostics identifiable outside workload
data. Test the public piped app-command path with JSON, binary data, blank lines,
partial lines and nonzero exits. Preserve interactive passthrough. Reconcile the
choice with [#72](https://github.com/omry/reploy/issues/72), which requests prefixes
even in redirected output; do not silently reverse that default. The related
[Codex terminal feedback](../CODEX_AGENT_WORKSPACE_GAPS.md#interactive-terminal-passthrough)
provides another consumer of stream preservation.

### Host-owned run receipts

Autosec needs a machine-readable record bound to each actual run: run identity,
immutable image identity, build-lock and runtime-policy digests, effective argv
and working directory, times, application result and cleanup outcome. Distinguish
application failure, infrastructure failure, timeout and incomplete execution.

Generate authoritative receipts on the host and publish them outside every
workload-writable path. Keep receipt JSON separate from command stdout. Define
partial receipts and atomic publication, concurrent runs, and sensitive argument
or environment handling. A guest-authored result is workload data, not trusted
host evidence. Image identity alone does not prove identical mutable mounts or
external state on a rerun; document that limitation and record relevant inputs.
Reuse existing generation/run identities rather than creating a parallel store
of authority. This needs a receipt contract before implementation.

### Per-command working directory and public environment

Secbox uses a guest shim to set cwd, HOME/XDG, PATH and PYTHONPATH. Autosec needs a
fixed argument vector with an explicit working directory and non-secret
environment overrides. Proposed `--cwd` and `--env` spellings are illustrative.

Assess whether existing execution-plan primitives permit a small independent
delivery. Define validation, precedence, reserved variables and receipt handling;
preserve executable/profile and filesystem authority checks. Qualify the public
app-command path and reject invalid inputs before effects. This extends
[the Codex working-directory need](../CODEX_AGENT_WORKSPACE_GAPS.md#direct-command-execution-with-a-working-directory)
and is separate from the backlog's private environment injection decision.

### Repeated-run latency

The trial reports approximately 0.85 seconds of overhead per command. Across 324
calls that is about 4.6 cumulative minutes, not necessarily elapsed trial time
because arms can run in parallel. The report does not provide a component timing
breakdown supporting the attribution to container startup.

Profile the complete command path, separating validation, locks, Docker calls,
container startup and cleanup. Prefer safe reuse or avoidable-work corrections
before adding a persistent execution mode. A warm container can preserve
processes and writable container state between commands; it does not retain the
same between-command isolation as fresh containers. Any session design must state
that distinction, ownership, concurrency and teardown behavior explicitly.

### Bind declarations and image reuse

Treat same-path bind shorthand and image reuse as separate requests. A shorthand
such as `same_path: true` is an unapproved convenience proposal. It must preserve
explicit host-access grants and validation; it is not urgent for current use.

Autosec wants environments with different runtime paths to reuse an identical
validated image. The current adapter also changes environment ID and declared
command argv, so its four environments are not a controlled bind-only comparison.
Distinguish invoking stage/build from rebuilding the image. Existing
`current_build_reuse.go` and runtime-only generation rebinding should be assessed
before introducing a new build path. Qualify actual reuse with unchanged image
inputs and separately validated runtime configuration; retain refusal when image
or policy evidence requires fresh validation. Link shared work to the backlog's
portable bind-source and deployment-local input items.

### Host-trusted files and output paths

Secbox v2 already keeps wrappers, control state and host run records outside the
writable arm directory. Preserve that boundary. Treat files produced through
`--output-dir` as untrusted workload artifacts, even when their destination is
outside other writable mounts. Keep host receipts in a separate host-owned path.

Assess a focused warning for output destinations that overlap writable bind
sources, with actionable guidance about host trust and safe placement. Account
for aliases and symlinks within the existing output-path validation model; do not
claim a lexical path check proves isolation. Extend the existing P1 root-safe
output contract rather than duplicate it. A warning alone does not repair a
consumer layout that executes container-controlled files on the host.

Read-only submount carve-outs need separate design because current runtime-policy
validation rejects overlapping mount destinations. `noexec` does not prevent
file modification or interpreter execution and is not an integrity substitute.
Keep carve-outs out of the diagnostic hotfix unless the existing reviewed mount
contract already supports the required behavior.

### Command deadlines and client-death cleanup

Autosec currently wraps commands with an in-container `timeout`. It needs an
explicit execution deadline that terminates the owned container, bounds cleanup
and reports timeout separately from application and engine failures. Define
whether admission/queue time counts toward the deadline. Assess a focused
deadline delivery using existing context and owned-cleanup primitives.

The current transient path handles SIGINT/SIGTERM cancellation and cleanup;
client-death cleanup was not tested in the trial. Separate graceful termination
from SIGKILL, client crash, daemon loss and host failure. A killed client cannot
run its own cleanup. Stronger guarantees need an independent lifecycle owner or
an explicit recovery contract with a bounded detection/cleanup claim. Test each
promised case and retain unresolved cleanup evidence; do not promise immediate
cleanup for all failures or replace this work with resource limits.

## Delivery tracking

1. Assess raw streams and output-path diagnostics for independent hotfixes.
2. Evaluate cwd/public environment and deadlines against existing primitives;
   select bounded deliveries when their acceptance can be met independently.
3. Define host receipt semantics and profile build/run overhead. Keep larger
   session and mount changes separate from the immediate consumer fixes.
4. For each delivery, link implementation, exact released version and real
   Autosec adoption evidence here before marking the corresponding gap closed.

Resource limits and finer network control remain related existing needs. The
source also references [#349](https://github.com/omry/reploy/issues/349) for
application exit versus Docker-failure diagnostics; qualify its actual released
behavior before removing Secbox's compatibility filter. Recording or prioritizing
these needs does not itself implement a truth fix for any product gap.
