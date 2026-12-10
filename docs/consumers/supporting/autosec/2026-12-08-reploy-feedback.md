# Reploy feedback from secbox (security-trial sandboxes)

Source: secbox, the trial kit's sandbox layer
(~/.local/state/awd/security-workflow-integration/trial-kit/secbox). Each AI agent in a security trial
runs all the code it executes inside its own reploy 0.8.0.dev11 environment:
- an app built from a blueprint with a pinned base image and pinned Python requirements;
- the target and workflow mounted read-only, and the agent's directory writable;
- `reploy app --dir ENV --output-dir RUNDIR run -- CMD` once per command.

The first real use was the 2026-12-08 arbiter IMAP trial: 4 environments and 324 commands. There were
no sandbox failures, and the exit code always matched the command's.

Each item below was checked against docs/BACKLOG.md, docs/FUTURE_DIRECTIONS.md and the open issues on
2026-12-08. Already known and not repeated here: resource limits, finer network control, and #349
(app exit vs Docker failure). Once #349 lands, secbox can drop its filter for the "docker failed: exit
status N" line.

## 1. A way to turn off the output prefix when output is not a TTY
- Reploy prefixes every app output line with `[STAGING : id] ` whenever stdout is not a TTY
  (current_app_command_run.go:209-215).
- Secbox strips the prefix with a regex. Any program that reads the output through a pipe gets
  corrupted data.
- #72 asks for more prefixing, not an opt-out. CODEX_AGENT_WORKSPACE_GAPS.md covers only the TTY case.
- Ask: `--no-prefix`, or no prefix when stdout is not a TTY and the user did not request one.

## 2. A receipt for each run
- Ask: a machine-readable record of each `app run`, written to `--output-dir` or printed as JSON. It
  would hold the image digest, build-lock digest, runtime-policy digest, argv, working directory, start
  and end times, and exit code.
- Secbox needs a guest shim to record the exit code and timing, and still has no image identity per run.
  So a rerun cannot prove it used the same environment.
- The provenance items in FUTURE_DIRECTIONS cover blueprints and sources, not runs.

## 3. Working directory and environment for one transient command
- The secbox guest console script exists mostly to set the working directory, HOME/XDG, PATH and
  PYTHONPATH for one command.
- The working directory part appears in CODEX_AGENT_WORKSPACE_GAPS.md ("direct command execution with
  a working directory"), which is a Proposed doc, not the backlog. The environment part is not covered:
  the backlog's private environment injection item is about secrets.
- Ask: `app run --cwd DIR --env K=V`, and promote the working-directory item to the backlog.

## 4. Low-latency repeated runs
- Each run costs about 0.85 s, while the median command took 0.1 s. Over 324 calls that was about 4.6
  minutes, mostly container start.
- Ask: a warm environment or session that the user can `exec` into repeatedly, with the same
  isolation.
- The item-scoped sandbox lifecycle in the CODEX doc covers lifetime, not latency.

## 5. Same-path binds, and binds that do not need a new build
- Secbox declares every mount twice, with the same source and target path.
- The 4 trial environments differed only in their bind paths, yet each needed a full stage and build.
- The backlog's "deployment-local variable inputs" and "portable bind-source resolution" items cover
  choosing paths. Neither covers this shorthand or reusing one built image with different binds.
- Ask: a `same_path: true` bind shorthand, and binds as runtime inputs that do not need a rebuild.

## 6. Read-only carve-outs inside a writable bind, and an output-dir warning
- A secbox review found that the writable agent directory contained files the host later trusted: the
  host-executed wrapper, the run records and the `--output-dir`. Code in the container could rewrite
  them or replace them with symlinks.
- Secbox will move those files out of the mount. Reploy could help in two ways:
  - allow a read-only (or `noexec`) sub-path inside a writable bind;
  - warn when `--output-dir` is inside a writable bind of the same app.
- The P1 item "root-safe output-dir contracts" covers unsafe output targets but does not list this
  case. Carve-outs are not tracked anywhere.

## 7. A wall-clock timeout and cleanup when the client dies
- Ask: `app run --timeout DURATION` that stops the container, and a guarantee that the container is
  stopped when the `reploy` client is killed.
- Agents had to wrap commands in `timeout` inside the container.
- Client-death cleanup was not tested.
- No backlog item or issue mentions timeouts. This is separate from the known resource-limits work.
