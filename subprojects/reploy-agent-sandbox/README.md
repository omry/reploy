# Reploy agent sandbox

Run a coding agent, such as Codex or Claude Code, in an isolated
[Reploy](https://github.com/omry/reploy) environment. You choose the tools, the
skills, the input files and the limits.

**Early stage: it cannot run an agent yet.** This package is incubated in the
Reploy repository and is not published. Today it has one command, `generate`. It
checks a configuration and writes a Reploy blueprint for it. The agent programs
and the commands that build and run the sandbox come next.

## Generate a blueprint

You need Linux on x86_64, Python 3.14 and the `reploy` command of the same
checkout. In a new virtual environment, install both packages from the root of
the repository:

```bash
python -m pip install subprojects/reploy-blueprint-schema subprojects/reploy-agent-sandbox
```

Then try the [example](examples/coding-task):

```bash
cd subprojects/reploy-agent-sandbox/examples/coding-task
reploy-agent-sandbox generate --config conf/sandbox.yaml --out /tmp/example
```

`generate` reads local files only. It starts no container or agent, downloads
nothing and needs no account. It writes a new directory:

| File | Content |
| --- | --- |
| `environment.blueprint.yaml` | The blueprint. `reploy validate` accepted it. |
| `settings.json` | The settings that all tasks share |
| `skills/` | Exact copies of the selected skills |
| `task/` | The selected task: its text, its settings and copies of its input files |
| `sources.json` | Where everything came from, with hashes, and the program versions |

Exit code 0 means success, 2 means that the input is wrong, 5 means that a file
operation failed and 7 means that the command was stopped. After any of these errors
the new directory is removed. `--json` prints one JSON result.

## Start from your own blueprint

The environment is an ordinary Reploy blueprint. Put your own in `conf/blueprint/`
and select it:

```bash
reploy-agent-sandbox generate --config conf/sandbox.yaml blueprint@environment.blueprint=my-blueprint
```

`generate` keeps every value in it and adds the directories that the agent will use,
below `/sandbox` and at the targets of your `inputs`. It never changes your file.
Comments are not copied.
Know these limits:

- The agent will get the network access of the blueprint, because Reploy sets it for
  the whole environment.
- The blueprint must support `linux/amd64`.
- An application or command named `agent` and mount names that start with `agent_`
  are reserved. Your own mounts cannot overlap the agent's directories or storage.
- A server that the blueprint defines will not run next to the agent.
- Text that looks like another value, such as `yes`, `1.10` or `010`, must be in
  quotes. YAML readers do not agree about such text, so `generate` refuses it
  instead of changing it.

## Configuration

`conf/sandbox.yaml` holds what stays the same for every task. Each directory next to
it is a group of options, and `defaults` selects one from each:

- `blueprint@environment.blueprint`: the blueprint
- `agent`: the agent program and its exact version
- `task`: what the agent must do. Select `null` for no task.

A file in a group can start from another file of the same group, as
`blueprint/with-git.yaml` does. Files are combined by
[Hydra](https://hydra.cc): mappings are merged, lists are replaced, and later files
win.

Change one value or select another option on the command line:

```bash
reploy-agent-sandbox generate --config conf/sandbox.yaml task=review task.limits.wall_seconds=120
```

`${vars.name}` refers to another value. A configuration cannot run code or read an
environment variable.

All paths in the configuration are relative to the directory of `sandbox.yaml`.

### What a task can do

Someone else can write a task. It can set only the fields in `task_fields`. It
cannot change the agent, the blueprint or any other shared setting. Its text and
input files must be below `task_root`, which is the directory of `sandbox.yaml`
unless you set it. The task can use every file there, so keep private files
somewhere else.

`sandbox.yaml`, the other groups and the overrides on the command line are yours.
They can select skills from any place that you can read.

### Skills and input files

Every skill and input has a manifest that lists exactly which files to copy. A file
that is not listed is not copied. `generate` stops if a listed file changed, or if
the file, the source directory or a directory between them is a link. For a task,
this applies to everything below `task_root`:

```json
{
  "schema_version": 1,
  "files": [{"path": "hello.py", "sha256": "d64e5712...", "executable": false}]
}
```

## Develop

```bash
nox -s agent-sandbox
```
