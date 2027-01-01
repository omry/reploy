---
sidebar_position: 2
title: App runs
---

Reploy records every `reploy app` command as a run. You can find a run, see what
is known about it, stop it and clean it up, even after the terminal or program
that started it is gone. This page is for people and programs that must not lose
track of an app command.

:::warning Runs that lost their client

If the `reploy app` process is gone but its app still runs, some later Reploy
commands end that app **immediately**, without a chance to finish. These are
`app`, `shell`, `up`, `down`, `restart`, `install`, `uninstall`, `stage
--remove`, a forced stage replacement and `controlled-session run` for the same
deployment. To let the app finish, wait until `reploy runs inspect` shows `process_state: exited` before
you run one of them.

:::

## Give a run a file

```bash
mkdir -p ./task-42
reploy app --dir ./my-app --run-id-file ./task-42/attempt-1.runid export --all
```

Reploy writes the new run ID to the file before the app can start. The directory
must exist. If the file already exists, the command refuses and starts nothing.
Use a new file for each attempt that you intend to make:

- The file exists: a run with that ID was recorded. Inspect it before you decide
  to try again.
- The file does not exist: this command did not start the app, unless the file
  was lost or removed later. `reploy runs list --all` still shows recent runs.

Reploy never deletes or rewrites the file. The ID only names a run. It gives no
access and no permission.

## See what is known

```bash
reploy runs list                      # active and waiting runs
reploy runs list --all                # also unresolved and finished runs
reploy runs inspect "$(cat ./task-42/attempt-1.runid)" --format json
```

Both commands only read. They do not clean up, build or start anything. `list`
uses recorded state only. `inspect` also asks the container engine that ran the
app about that one container. `orphaned` in the list means that the Reploy
client is gone. The app may still be running.

Read these fields together to learn how a run ended:

| `availability` | Meaning |
| --- | --- |
| `active` | The Reploy client still manages the run. |
| `unresolved` | The client is gone and work remains. |
| `settled` | The run is over and its container is gone. |
| `abandoned` | Tracking was given up. Nothing shows that the container is gone. |
| `unavailable` | No record remains. |

- `terminal_cause` says who ended the run. The app ended by itself only if it is
  `exited`. `stopped` and `canceled` mean that Reploy or the user ended it.
  `abandoned-unverified` means that tracking was given up. `null` is normal for
  an active run. Later it means that Reploy does not know.
- `started: no` on a settled run means that the app never ran. On an active run
  it means that the app has not started yet, so do not start another attempt.
- `exit_code` is only ever the exit code that the engine reported. It is `null`
  when nobody observed one. A stopped app can have one too. `client_exit_code`
  is what the attached client saw.
- `process_state`, `container_state` and `cleanup_state` are separate facts.
  `unknown` means that Reploy does not know.
- `reason_codes` explain what is missing. They can include a problem that an
  earlier command recorded. `engine_reachable` describes the current answer. It
  is `not-probed` if there was nothing to ask, for example for a settled run.
- `found: false` never means that the run did not happen. The record may be too
  old, or `--dir` may name another deployment. A staging and an installed
  deployment have separate records. `evicted_count` and `oldest_retained_at`
  describe what this one still covers.

An unknown run and an unreachable engine are valid answers with exit code 0.
Exit code 1 means that Reploy could not read the deployment in time. With
`--format json` it then prints a `runs-error-v1` object with one of the codes
`request-timeout`, `deployment-missing`, `access-denied` or `state-unavailable`.
Exit code 2 is a usage error and prints no JSON.

## Stop a run

```bash
reploy runs stop RUN_ID --format json
```

Stop cancels a waiting run. For a started app it checks the engine and the
container's ownership labels, stops exactly that container, records the exit
code, removes the container and verifies that it is gone.

| `action` | Meaning |
| --- | --- |
| `canceled` | The run was still waiting. The app never started. |
| `stopped` | Reploy ended the app, or removed its container before the app started. See `started`. |
| `reconciled` | The app had already ended. Reploy recorded and cleaned it up. |
| `none` | Reploy recorded no end of the run now. If the exit code is 1, the app may still have received a stop. |

- Exit code 0: the stop is complete, or the run was already settled, abandoned
  or has no record.
- Exit code 1: the stop is incomplete or refused. `error_codes` and `result` say
  why and what remains. Repeat the same command. It continues, and it never
  starts work. For the code `uncertain-create`, see
  [below](#when-a-container-was-never-confirmed).

`complete: true` means that nothing is left to do. It is also `false` for a run
without a record and for an abandoned run. There is nothing to repeat for those.

## Time limits

`--timeout` limits a whole `runs` command, including the wait for the deployment
lock: 10 seconds for `list` and `inspect`, 30 seconds for `stop` and `abandon`.
The global `--docker-timeout` limits how long `stop` and `abandon` wait for the
first answer from the engine, and how long `inspect` waits for the engine at
all. Its default is 5 seconds.

`runs stop` gives an app up to 10 seconds to end by itself, or less if the
request has less time.

`restart` and `down` without `--wait`, and `--force` with `up`, `install`,
`uninstall` or `stage --remove`, stop all runs of the deployment. They have 30
seconds for all runs together, and several apps share the first half of it. If
the time runs out, or an app cannot be stopped, the command refuses to continue
and keeps the unfinished runs. Run it again.

`reploy app` waits for the engine to create the container without a time limit
of its own, and holds the deployment lock while it waits. `runs` commands for
that deployment then reach their own limits. Other commands wait. Ctrl-C ends
the wait, but can leave a run whose container was never confirmed.

## When a container was never confirmed

If the client dies, or the engine fails, while a container is being created,
Reploy cannot know whether the container will still appear. The run stays
unresolved with the reason `uncertain-create`. A failed creation, for example
because an image is missing, can also leave a run in this state. The error alone
does not prove that nothing was created.

You can still restart or stop the deployment, but not remove or uninstall it.
Removal would delete the only record of the container. `runs stop` settles the
run if the container appears.

If you have checked that no container appeared, you can stop tracking the run:

```bash
reploy runs abandon RUN_ID --acknowledge-unverified
```

This stops and removes nothing, and it does not prove that the container is
gone. If a delayed container appears later, you must remove it. The history
shows the run as `abandoned`, never as cleaned up.

Exit code 0 means that the run is no longer tracked. Exit code 1 means that the
request was refused, or that no record remains to confirm it. Reploy refuses to
abandon a run whose client is still running, whose container is known, or whose
engine does not answer or is a different one.

## History

Each deployment keeps its newest 100 finished and abandoned runs in its own
`.reploy` directory. Unsettled runs are always kept and do not count. A
deployment can have at most 256 unsettled app runs. After that, new app commands
are refused until you settle some.

Change the limit in the blueprint:

```yaml
environment:
  settings:
    run_history:
      limit: 100      # 0 to 1000
      max_age: 30d    # optional; no age limit by default
```

`max_age` is one or more whole numbers with the units `d`, `h`, `m` and `s`. Use
each unit at most once, in that order, for example `30d` or `1d12h`. The total
must be between one second and `3650d`.

A lower limit deletes older records when you next stage or install. Runs that
end in the same second are ordered by run ID, so a very low limit can drop the
later one. With `limit: 0`, no result is kept after a run is settled. Reploy
applies `max_age` only when a command changes the deployment, not on a timer.
Changing only these settings does not rebuild an image that Reploy can otherwise
reuse. A staged deployment still needs `reploy build` after the change, before
it runs app commands again.

Records hold no arguments, environment values, output or credentials. Removing a
deployment removes its history. Export what you need longer.

## Engines and older versions

App commands need a local engine with a stable ID, or local Podman on Linux. The
[support matrix](support-matrix.md) lists the supported platforms. Recovery
after a lost client is tested with Docker on Linux and macOS, and with Docker
Desktop on Windows (amd64). On Windows (arm64) it is tested with a Docker engine
in an emulated Linux machine, not with Docker Desktop.

The `assurance` field marks runs that Reploy cannot verify in this way:
`legacy-unverified` for app runs that an older version recorded, `legacy` for
shells, and `controlled-session` for [controlled
sessions](controlled-sessions.md). Reploy stops them as before. A stop of a
controlled session is complete when both of its containers are removed. The
command that started the session then removes its network.

If a blueprint sets `run_history`, raise its
[`requires_reploy`](version-support.md). Older versions reject the field.

An older version can also refuse to read a deployment that has recorded app
runs. To go back to one:

1. With this version, let all runs finish or stop them, and abandon those that
   cannot be settled.
2. Remove `run_history` from the blueprint, then stage or install once more with
   this version. This also removes the setting from the saved deployment state.
3. Stage or install again with the older version.
