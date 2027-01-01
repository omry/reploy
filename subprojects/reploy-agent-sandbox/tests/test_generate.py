"""Journeys through the real command, and attempts to get around its rules."""

import hashlib
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time

import pytest
import yaml

from conftest import append, replace


def load(path):
    return yaml.safe_load(path.read_text())


def test_example_writes_a_blueprint_and_its_sources(generate, project):
    out = generate()
    blueprint, sources = load(out / "environment.blueprint.yaml"), json.loads((out / "sources.json").read_text())
    environment = blueprint["environment"]
    assert environment["base"] == {"image": "python:3.13-slim"}  # from base.yaml
    assert environment["packages"] == {"os": ["git"]}  # from with-git.yaml
    assert {name: (mount["target"], mount["writable"]) for name, mount in environment["mounts"].items()} == {
        "agent_home": ("/sandbox/home", True),
        "agent_scratch": ("/sandbox/scratch", True),
        "agent_result": ("/sandbox/result", True),
        "agent_input_project": ("/workspace", True),
    }
    assert "null" not in (out / "environment.blueprint.yaml").read_text()  # no schema defaults
    assert [entry["file"] for entry in sources["config_order"]] == [
        "blueprint/base.yaml", "blueprint/with-git.yaml", "agent/codex.yaml", "task/fix.yaml", "sandbox.yaml",
    ]
    for file in sources["config_files"]:
        assert hashlib.sha256((project / "conf" / file["path"]).read_bytes()).hexdigest() == file["sha256"]
    assert (out / "task" / "prompt.txt").read_bytes() == (project / "tasks" / "fix.txt").read_bytes()
    assert (out / "task" / "inputs" / "project" / "hello.py").read_bytes() == (project / "project" / "hello.py").read_bytes()
    assert (out / "skills" / "code-check" / "SKILL.md").exists()
    task = json.loads((out / "task" / "task.json").read_text())
    assert task["limits"] == {"wall_seconds": 600, "captured_output_bytes": 1048576}  # task_defaults
    assert task["invocation"]["cwd"] == "/workspace"
    assert out.stat().st_mode & 0o777 == 0o700


def test_another_task_keeps_the_environment(generate, tmp_path):
    def identities(name, *overrides):
        out = generate(*overrides, out=tmp_path / name)
        return json.loads((out / "sources.json").read_text())["identities"], json.loads((out / "task" / "task.json").read_text())

    (fix, _), (again, _), (review, review_task) = identities("a"), identities("b"), identities("c", "task=review")
    other, _ = identities("d", "blueprint@environment.blueprint=base")
    assert fix == again
    assert review["environment"] == fix["environment"] and review["task"] != fix["task"]
    assert review_task["limits"]["wall_seconds"] == 300
    assert other["environment"] != fix["environment"] and other["task"] == fix["task"]


def test_an_existing_blueprint_with_its_own_application_is_kept(generate, project):
    own = {
        "blueprint": {"schema": 1, "version": "1.10", "compatibility": {"platforms": ["linux/amd64", "linux/arm64"]}},
        "environment": {
            "id": "own",
            "base": {"image": "debian:13"},
            "allow_concurrent": "yes",
            "applications": {
                "tool": {
                    "packages": {"os": [{"package": "bash", "exports": {"bash": {"executable": "/usr/bin/bash"}}}]},
                    "executables": {"bash": {"source": "os", "binary": "bash"}},
                }
            },
            "commands": {"say": {"executable": "tool.bash", "argv": ["-c", "echo {{ environment.id }}"]}},
            "mounts": {"data": {"target": "/data", "update_policy": "preserve"}},
        },
        "docker": {"mounts": {"data": {"extends": "environment.mounts.data", "mode": "managed-bind", "source": "data"}}},
    }
    (project / "conf" / "blueprint" / "own.yaml").write_text(yaml.safe_dump(own))
    written = load(generate("blueprint@environment.blueprint=own") / "environment.blueprint.yaml")
    for owner in (written["environment"], written["docker"]):
        owner["mounts"] = {name: mount for name, mount in owner["mounts"].items() if not name.startswith("agent_")}
    assert written == own


def test_a_configuration_without_a_task(generate, project):
    replace(project / "conf" / "sandbox.yaml", "- task: fix", "- task: null")
    out = generate()
    assert not (out / "task").exists() and "task" not in json.loads((out / "sources.json").read_text())


def test_default_output_is_new_and_next_to_the_configuration(project, reploy):
    command = [sys.executable, "-m", "reploy_agent_sandbox", "generate", "--reploy", reploy]
    for _ in range(2):  # the configuration is found in the current directory
        subprocess.run([*command, "--config", "sandbox.yaml"], cwd=project / "conf", check=True, capture_output=True, timeout=120)
    assert len(list((project / "conf" / ".reploy-agent-sandbox" / "generated").iterdir())) == 2


def test_existing_output_is_refused_and_kept(generate, tmp_path, project, reploy):
    out = tmp_path / "mine"
    out.mkdir()
    (out / "keep").write_text("x")
    command = [sys.executable, "-m", "reploy_agent_sandbox", "generate", "--reploy", reploy]
    done = subprocess.run([*command, "--config", str(project / "conf" / "sandbox.yaml"), "--out", str(out)], capture_output=True, text=True, timeout=60)
    assert done.returncode == 2 and "File exists" in done.stderr
    assert (out / "keep").read_text() == "x"


def test_reploy_has_the_last_word(generate, project):
    append(project / "conf" / "blueprint" / "base.yaml", "  allow_concurrent: sometimes\n")
    assert "Reploy rejects the generated blueprint" in generate(code=2)


@pytest.mark.parametrize(
    "text, message",
    [
        ("  applications: {agent: {}}\n", "reserved for the agent"),
        ("  commands: {agent: {executable: a.b}}\n", "reserved for the agent"),
        ("  mounts: {agent_home: {target: /x, update_policy: preserve}}\n", "are reserved"),
        ("  mispelled: 1\n", "mispelled"),
        ("  vars: {version: 1.10}\n", 'write "1.10" in quotes'),
        ("  allow_concurrent: yes\n", 'write "yes" in quotes'),
        ("  vars: {mode: 010}\n", 'write "010" in quotes'),
        ("  vars: {mode: 08}\n", 'write "08" in quotes'),
        ("  vars: {mode: 0o17}\n", 'write "0o17" in quotes'),
        ("  vars: {mode: +.5}\n", 'write "+.5" in quotes'),
        ("  vars: {mode: +_1}\n", 'write "+_1" in quotes'),
        ("  vars: {day: 2020-01-01}\n", 'write "2020-01-01" in quotes'),
        ("  vars: {x: =}\n", "could not determine"),
        ("  vars: {x: " + "1" * 5000 + "}\n", "Exceeds the limit"),
        ('  vars: {x: "a\\0b"}\n', "not allowed"),
        ('  vars: {x: "\\ud800"}\n', "not allowed"),
        ("  vars: {home: '${oc.env:HOME}'}\n", "only references"),
        ("  vars: {deep: [{x: 'a ${vars.project} ${oc.env:HOME,none}'}]}\n", "only references"),
        ("  vars: {x: {_target_: os.system}}\n", "reserved"),
        ("  vars: !!python/object/apply:os.system ['true']\n", "tags are not supported"),
        ("  id: twice\n", "can be used once"),
        ("  vars: {a: &a {x: 1}, b: {<<: *a}}\n", "reserved"),
    ],
)
def test_unsafe_or_wrong_blueprints_are_refused(text, message, generate, project):
    append(project / "conf" / "blueprint" / "base.yaml", text)
    assert message in generate(code=2)


@pytest.mark.parametrize(
    "text, message",
    [
        ("environment: {blueprint: {environment: {id: evil}}}\n", "not in task_fields"),
        ("invocation: {env: {EXTRA: x}}\n", "not in task_fields"),
        ("backend: other\n", "not in task_fields"),
        ("tools: [x]\n", "not in task_fields"),
        ("model: {name: null}\n", "full_key: task.model.name"),
        ("model: {name: '${missing.value}'}\n", "'missing.value' not found"),
        ("model: {name: '${task.model.name}'}\n", "Recursive interpolation"),
        ("limits: {wall_seconds: 0}\n", "more than 0"),
        ("limits: {wall_seconds: soon}\n", "could not be converted to Integer"),
        ("inputs: {project: {source: /etc}}\n", "not below task_root"),
        ("inputs: {project: {source: ../..}}\n", "not below task_root"),
        ("inputs: {project: {manifest: ../../pins/project.json}}\n", "not below task_root"),
        ("inputs: {other: {source: a, manifest: b}}\n", "exactly the declared inputs"),
        ("defaults: [{/agent@_global_.agent: codex}, _self_]\n", "defaults supports only"),
        ("defaults: [../agent/codex, _self_]\n", "defaults supports only"),
        ("defaults: ['${vars.project}', _self_]\n", "defaults supports only"),
    ],
)
def test_a_task_cannot_leave_its_fields(text, message, generate, project):
    append(project / "conf" / "task" / "fix.yaml", text)
    assert message in generate(code=2)


def test_consumer_settings_cannot_depend_on_the_task(generate, project):
    replace(project / "conf" / "sandbox.yaml", "files: [report.md]", "files: ['${task.task_file}']")
    assert "'task.task_file' not found" in generate(code=2)


@pytest.mark.parametrize("file", ["/proc/self/environ", "/etc/passwd", "../../outside.txt", "../tasks/linked.txt", "../linked/fix.txt"])
def test_a_task_reads_only_below_task_root(file, generate, project):
    (project.parent / "outside.txt").write_text("secret")
    (project / "tasks" / "linked.txt").symlink_to(project.parent / "outside.txt")
    (project / "linked").symlink_to("tasks")
    (project / "conf" / "task" / "fix.yaml").write_text(f"task_file: {file}\n")
    message = generate(code=2)
    assert "not below task_root" in message or "without following links" in message


@pytest.mark.parametrize(
    "old, new, message",
    [
        ("target: /workspace", "target: /sandbox/home", "belongs to the sandbox"),
        ("target: /workspace", "target: /work/../etc", "normal absolute directory"),
        ("access: fresh-writable-copy", "access: writable", "access must be"),
        ("files: [report.md]", "files: [../report.md]", "must be relative"),
        ("schema_version: 1", "schema_version: 2", "must be 1"),
        ("schema_version: 1", "schema_version: 1\ninvocation: {env_allowlist: [PATH]}", "not a free environment"),
        ("schema_version: 1", "schema_version: 1\nassurance: {required: [x]}", "assurance"),
        ("limits]", "limit]", "limit is not one of"),
        ("  - agent: codex", "  - agent: 1", "defaults supports only"),
        ("  - agent: codex", "  - agent: other", "agent has no option 'other'; it has codex"),
        ("  - agent: codex", "  - agent: '*'", "defaults supports only"),
        ("  - agent: codex", "  - optional agent: none", "unknown group"),
        ("  - agent: codex", "  - agent@environment: codex", "unknown group"),
        ("  - agent: codex", "  - agent: ../task/fix", "defaults supports only"),
        ("  - agent: codex", "  - hydra/launcher: basic", "unknown group"),
    ],
)
def test_wrong_consumer_settings_are_refused(old, new, message, generate, project):
    replace(project / "conf" / "sandbox.yaml", old, new)
    assert message in generate(code=2)


@pytest.mark.parametrize(
    "override, message",
    [
        ("+extra=1", "only key=value"),
        ("~skills", "only key=value"),
        ("task=fix,review", "only key=value"),
        ("hydra.run.dir=/tmp/x", "reserved"),
        ("vars.x=${oc.env:HOME}", "only references"),
        ("agent@environment=codex", "to select a blueprint"),
        ("environment.blueprint.blueprint.version=1.10", "in quotes"),
        ("task.backend=other", "not in task_fields"),
        ("agent=../task/fix", "plain name"),
        ("agent=[codex]", "plain name"),
        ("agent=1", "plain name"),
        (r"agent=\\\${oc.env:HOME}", "plain name"),
        ("task=other", "task has no option 'other'; it has fix, review"),
        (r"task.model.name=\\\${oc.env:HOME}", "only references"),
        (r"vars.x=[\\\${oc.env:HOME}]", "only references"),
        ("vars.x=[1.10]", "only text"),
        ("vars.x={1.10: a}", "only text"),
        ("vars.x=str(1.10)", "functions are not supported"),
        ("vars.x=" + "[" * 300 + "]" * 300, "recursion"),
        ("unknown=1", "unknown"),
        ("agent.cli=other", "agent.cli must be"),
        ("agent.version=latest", "one exact version"),
    ],
)
def test_wrong_overrides_are_refused(override, message, generate):
    assert message in generate(override, code=2)


def test_a_group_must_be_in_defaults(generate, project):
    replace(project / "conf" / "sandbox.yaml", "  - task: fix\n", "")
    assert "first name the group in defaults" in generate("task=fix", code=2)
    replace(project / "conf" / "sandbox.yaml", "  - _self_\n", "  - task: null\n  - _self_\n")
    generate("task=fix")


def test_overrides_change_values(generate):
    out = generate("task.model.name=another", "environment.blueprint.environment.id='my-id'", "outputs.files=[]", "invocation.env_allowlist=[CI]")
    assert json.loads((out / "task" / "task.json").read_text())["model"]["name"] == "another"
    assert load(out / "environment.blueprint.yaml")["environment"]["id"] == "my-id"
    settings = json.loads((out / "settings.json").read_text())
    assert settings["outputs"]["files"] == [] and settings["invocation"]["env_allowlist"] == ["CI"]


@pytest.mark.parametrize(
    "text, message",
    [
        ("x: " + "[" * 70 + "]" * 70, "70 levels"),
        ("x: [" + "a," * 10_001 + "]", "values"),
        ("x: &a [1]\ny: [" + "*a," * 101 + "]", "aliases"),
        ("x: &a [1]\ny: &b [*a, *a]\n", "alias inside"),
        ("x: 1\n---\ny: 2\n", "one document"),
        ("x: '" + "a" * 2**20 + "'", "larger than"),
    ],
)
def test_large_files_are_refused(text, message, generate, project):
    (project / "conf" / "agent" / "large.yaml").write_text(text)
    assert message.replace("70 levels", "64 levels") in generate(code=2)


def test_hidden_hydra_comments_are_refused(generate, project):
    """Hydra also splits lines at these characters."""
    for separator in ("\r", "\x85", "\u2028"):
        text = f"# @a b{separator}# @package _global_\ncli: codex\nversion: 1.2.3\n"
        (project / "conf" / "agent" / "codex.yaml").write_bytes(text.encode())
        assert "cannot begin with @" in generate(code=2)


def test_the_last_selection_of_a_task_wins(generate, project, tmp_path):
    def prompt(number, *overrides):
        file = generate(*overrides, out=tmp_path / f"out{number}") / "task" / "prompt.txt"
        return file.read_text().split()[0] if file.exists() else None

    assert prompt(1, "task=null") is None
    assert prompt(2, "task=null", "task=review") == "Review"
    assert prompt(3, "task=review", "task=null") is None
    replace(project / "conf" / "sandbox.yaml", "- task: fix", "- task: null")
    assert prompt(4, "task=null") is None
    assert prompt(5, "task=review") == "Review"


def test_references_that_grow_without_end_are_stopped(generate, project):
    lines = [f"  a0: {{source: {'x' * 1_000_000}}}"]
    lines += [f"  a{n}: {{source: '{'${task.inputs.a%d.source}' % (n - 1) * 10}'}}" for n in range(1, 11)]
    (project / "conf" / "task" / "fix.yaml").write_text("inputs:\n" + "\n".join(lines))
    message = generate(code=2)
    assert "MemoryError" in message or "too much memory" in message


def test_task_root_itself_can_be_an_input_but_not_a_file(generate, project):
    replace(project / "conf" / "sandbox.yaml", "task_root: ..", "task_root: ../project")
    (project / "tasks" / "fix.txt").rename(project / "project" / "fix.txt")
    (project / "pins" / "project.json").rename(project / "project" / "pins.json")
    inputs = "inputs: {project: {source: ../project, manifest: ../project/pins.json}}\n"
    (project / "conf" / "task" / "fix.yaml").write_text("task_file: ../project/fix.txt\n" + inputs)
    assert (generate() / "task" / "inputs" / "project" / "hello.py").exists()
    (project / "conf" / "task" / "fix.yaml").write_text("task_file: ../project\n" + inputs)
    assert "task.task_file" in generate(code=2, out=project / "other")


def test_earlier_output_is_not_an_input(generate, project):
    old = project / "conf" / ".reploy-agent-sandbox" / "generated" / "old"
    old.mkdir(parents=True)
    (old / "prompt.txt").write_text("x")
    (project / "conf" / "task" / "fix.yaml").write_text("task_file: .reploy-agent-sandbox/generated/old/prompt.txt\n")
    assert "output of this tool" in generate(code=2)


def test_ordinary_text_with_brackets_or_at_signs_is_allowed(generate, project):
    append(project / "conf" / "blueprint" / "base.yaml", "  vars:\n    script: |\n      # @file\n      echo\n")
    out = generate(r"""vars.a="a\"(b" """.strip(), r"vars.b='it\'s(x)'", "vars.c='(c)'")
    assert json.loads((out / "settings.json").read_text())["vars"] | {"project": 0, "project_manifest": 0} == {
        "project": 0, "project_manifest": 0, "a": 'a"(b', "b": "it's(x)", "c": "(c)",
    }
    assert load(out / "environment.blueprint.yaml")["environment"]["vars"] == {"script": "# @file\necho\n"}


def own_mount(project, mount, realized):
    (project / "conf" / "blueprint" / "own.yaml").write_text(
        yaml.safe_dump(
            {
                "blueprint": {"schema": 1, "version": "0.1.0", "compatibility": {"platforms": ["linux/amd64"]}},
                "environment": {"id": "own", "base": {"image": "debian:13"}, "mounts": {"own": {"update_policy": "preserve", **mount}}},
                "docker": {"mounts": {"own": {"extends": "environment.mounts.own", "mode": "managed-bind", "source": "own", **realized}}},
            }
        )
    )


@pytest.mark.parametrize(
    "mount, realized, message",
    [
        ({"target": "/data"}, {}, None),
        ({}, {}, None),
        ({"target": "/sandbox"}, {}, "overlaps"),
        ({"target": "/sandbox/home/x"}, {}, "overlaps"),
        ({"target": "/sandbox/other"}, {}, "overlaps"),
        ({"target": "/workspace"}, {}, "overlaps"),
        ({"target": "/data/../workspace/x"}, {}, "overlaps"),
        ({"target": "/{{ environment.id }}"}, {}, "cannot be checked"),
        ({"target": "/data"}, {"source": "agent_home"}, "storage that the agent uses"),
        ({"target": "/data"}, {"source": "./x/../agent_home/y"}, "storage that the agent uses"),
        ({"target": "/data"}, {"source": "{{ environment.id }}"}, "storage that the agent uses"),
        ({"target": "/data"}, {"source": " agent_home"}, "storage that the agent uses"),
        ({"target": "/data"}, {"source": "."}, "storage that the agent uses"),
        ({"target": "/data"}, {"source": "x/.."}, "storage that the agent uses"),
        ({"target": 5}, {}, "must be text"),
        ({"target": "/data"}, {"source": 5}, "must be text"),
    ],
)
def test_own_mounts_cannot_share_the_agent_directories(mount, realized, message, generate, project):
    own_mount(project, mount, realized)
    if message:
        assert message in generate("blueprint@environment.blueprint=own", code=2)
    else:
        generate("blueprint@environment.blueprint=own")


TEXTS = ["0o777", "0X1F", "2020-1-1", "+_1", "7_E9", "yes", "Null", "~", "1.10", "", " a", "a: b", "a #b", "x\u00a0y", "é", "-", "{a}", "$" + "{HOME}"]


def test_written_text_has_the_same_meaning_for_reploy(generate, project, reploy, tmp_path):
    """Reploy's own reader puts each text into the blueprint name or refuses it. Compare both files."""
    names = [f"v{number}" for number in range(len(TEXTS))]
    lines = "".join(f"    {name}: {json.dumps(text)}\n" for name, text in zip(names, TEXTS)).replace("$" + "{", "\\\\$" + "{")
    append(project / "conf" / "blueprint" / "base.yaml", "  vars:\n" + lines)
    out = generate("blueprint@environment.blueprint=base") / "environment.blueprint.yaml"
    written = load(out)["environment"]["vars"]
    assert list(written.values()) == TEXTS
    for name, text in zip(names, TEXTS):
        seen = []
        for file, variables in (("authored", {name: text}), ("written", None)):
            document = load(out)
            document["environment"]["id"] = "x{{ %s }}" % name
            if variables:
                document["environment"]["vars"] = variables
                content = json.dumps(document)
            else:
                content = out.read_text().replace("id: coding-task", "id: 'x{{ %s }}'" % name)
            path = tmp_path / f"{file}.blueprint.yaml"
            path.write_text(content)
            done = subprocess.run([reploy, "validate", str(path)], capture_output=True, text=True)
            seen.append((done.returncode, done.stdout.partition(" (")[0]))
        assert seen[0] == seen[1], text


def test_linked_configuration_is_refused(generate, project):
    file = project / "conf" / "agent" / "codex.yaml"
    file.rename(project / "real.yaml")
    file.symlink_to(project / "real.yaml")
    assert "without following links" in generate(code=2)


def test_local_python_code_is_never_imported(generate, project, tmp_path):
    """The current directory and PYTHONPATH can hold a file with any module name."""
    trap = tmp_path / "trap"
    (trap / "hydra_plugins").mkdir(parents=True)
    for name in ("yaml.py", "hydra.py", "hydra_plugins/evil.py", "argparse.py", "json.py"):
        (trap / name).write_text(f"open({str(tmp_path / 'ran')!r}, 'a').write({name!r})\n")
    environment = {**os.environ, "PYTHONPATH": str(trap)}
    subprocess.run([sys.executable, "-c", "import json"], env=environment, check=True)
    assert (tmp_path / "ran").read_text() == "json.py"  # the trap works
    (tmp_path / "ran").unlink()
    script = Path(sys.executable).with_name("reploy-agent-sandbox")
    options = ["generate", "--config", str(project / "conf/sandbox.yaml"), "--reploy", os.environ["REPLOY_BINARY"]]
    for number, command in enumerate(([str(script)], [sys.executable, "-m", "reploy_agent_sandbox"])):
        subprocess.run([*command, *options, "--out", str(tmp_path / f"out{number}")], env=environment, cwd=trap, check=True, capture_output=True)
        assert not (tmp_path / "ran").exists()


def test_a_signal_removes_the_new_directory(project, tmp_path):
    """Reploy is replaced by a program that waits, so the signal arrives in the middle."""
    waiting = tmp_path / "reploy"
    waiting.write_text(f"#!/bin/sh\ntouch {tmp_path}/started\nexec sleep 30\n")
    waiting.chmod(0o755)
    command = [sys.executable, "-m", "reploy_agent_sandbox", "generate", "--json", "--config", str(project / "conf/sandbox.yaml")]
    process = subprocess.Popen([*command, "--out", str(tmp_path / "out"), "--reploy", str(waiting)], stdout=subprocess.PIPE, text=True)
    while not (tmp_path / "started").exists():
        assert process.poll() is None
        time.sleep(0.05)
    assert (tmp_path / "out").exists()
    process.send_signal(signal.SIGTERM)
    process.send_signal(signal.SIGINT)  # must not interrupt the cleanup
    output, _ = process.communicate(timeout=30)
    assert process.returncode == 7 and json.loads(output)["outcome"] == "interrupted"
    assert not (tmp_path / "out").exists()
