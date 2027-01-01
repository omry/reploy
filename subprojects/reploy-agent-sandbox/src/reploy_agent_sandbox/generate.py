"""Write an ordinary Reploy blueprint and a record of everything it came from."""

import hashlib
from importlib import import_module, metadata
import json
import os
from pathlib import Path, PurePosixPath
import platform
import re
import secrets
import shutil
import subprocess

import yaml

from .capture import STATE_DIRECTORY, CapturedFile, capture_manifest, instructions, read_file, write_files
from .config import compose_settings
from .errors import Invalid
from .settings import RESERVED_DIRECTORY, overlaps

MAX_TASK_TEXT = 2**20
VALIDATE_SECONDS = 60
BLUEPRINT_FILE = "environment.blueprint.yaml"
AGENT = "agent"  # the application and command that the agent integration adds
# Private writable places for the agent program itself.
WORK_DIRECTORIES = ("home", "scratch", "result")


def output_directory(config, requested):
    """Create a new private directory and return its absolute path."""
    if requested is not None:
        path = Path(os.path.abspath(requested))
    else:
        path = Path(config).parent.resolve() / STATE_DIRECTORY / "generated" / secrets.token_hex(8)
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        if path.parent.resolve() != path.parent:
            raise Invalid(f"{path.parent} must not be a link")
    try:
        path.mkdir(mode=0o700)
    except OSError as error:
        raise Invalid(f"output directory {path}: {error.strerror}") from error
    return path


def generate(config, overrides, directory, reploy):
    """Fill a new output directory. The caller removes it after a failure."""
    composed = compose_settings(config, overrides)
    settings, root = composed.settings, composed.root
    skills = _skills(settings["skills"], root)
    task = settings.pop("task")
    settings.pop("task_defaults")
    settings["environment"].pop("blueprint")
    blueprint = _with_sandbox_mounts(composed.blueprint, settings["inputs"])
    sources = {
        "schema_version": 1,
        "config_root": str(root),
        "config_files": [file.identity() for file in composed.files],
        "config_order": composed.loaded,
        "overrides": composed.overrides,
        "skills": {name: _inventory(files) for name, files in skills.items()},
        "software": _software(reploy),
    }
    text = yaml.dump(blueprint, Dumper=BlueprintDumper, sort_keys=False, width=float("inf"))
    _write(directory / BLUEPRINT_FILE, text)
    _validate(reploy, directory / BLUEPRINT_FILE)
    for name, files in skills.items():
        write_files(directory / "skills" / name, files)
    environment = {"settings": settings, "blueprint": text, "skills": sources["skills"], "software": sources["software"]}
    identities = {"environment": _identity(environment)}
    _write_json(directory / "settings.json", settings)
    if task is not None:
        sources["task"], identities["task"] = _capture_task(task, root, settings["task_root"], directory / "task")
    sources["identities"] = identities
    _write_json(directory / "sources.json", sources)
    return {
        "blueprint": str(directory / BLUEPRINT_FILE),
        "settings": str(directory / "settings.json"),
        "sources": str(directory / "sources.json"),
        "task": str(directory / "task") if task is not None else None,
        "identities": identities,
    }


class BlueprintDumper(yaml.SafeDumper):
    """Quote text unless every YAML reader sees plain text."""

    def ignore_aliases(self, data):
        return True


def _represent_text(dumper, text):
    plain = re.fullmatch(r"[A-Za-z/][A-Za-z0-9_./+-]*", text) and text.lower() not in YAML_WORDS
    return dumper.represent_scalar("tag:yaml.org,2002:str", text, style=None if plain else '"')


YAML_WORDS = frozenset(("y", "n", "yes", "no", "on", "off", "true", "false", "null"))
BlueprintDumper.add_representer(str, _represent_text)


def _skills(declared, root):
    skills = {}
    for skill in declared:
        source, manifest = (Path(os.path.normpath(root / skill[key])) for key in ("source", "manifest"))
        _refuse_own_output(source, "skills")
        name = source.name
        if name in skills:
            raise Invalid(f"skills: two skills are named {name}")
        files = capture_manifest((source, PurePosixPath()), (manifest.parent, PurePosixPath(manifest.name)), f"skill {name}")
        if "SKILL.md" not in {file.path for file in files}:
            raise Invalid(f"skill {name}: the manifest must list SKILL.md")
        skills[name] = files
    return skills


def _capture_task(task, root, task_root, directory):
    task_root = Path(os.path.normpath(root / task_root))

    def locate(text, what):
        """A task may be written by someone else, so keep it below task_root."""
        path = Path(os.path.normpath(root / text))
        if os.path.isabs(text) or task_root not in (path, *path.parents):
            raise Invalid(f"{what}: {text} is not below task_root, which is {task_root}")
        _refuse_own_output(path, what)
        return task_root, PurePosixPath(path.relative_to(task_root))

    inputs = {
        name: capture_manifest(
            locate(source["source"], f"task.inputs.{name}.source"),
            locate(source["manifest"], f"task.inputs.{name}.manifest"),
            f"task input {name}",
        )
        for name, source in task["inputs"].items()
    }
    prompt = read_file(*locate(task["task_file"], "task.task_file"), MAX_TASK_TEXT, "task.task_file")
    try:
        empty = not prompt.content.decode("utf-8").strip()
    except UnicodeDecodeError as error:
        raise Invalid("task_file must be UTF-8 text") from error
    if empty:
        raise Invalid("task_file is empty")
    public = {key: value for key, value in task.items() if key not in ("inputs", "task_file")}
    sources = {"prompt": prompt.identity()["sha256"], "inputs": {name: _inventory(files) for name, files in inputs.items()}}
    write_files(directory, [CapturedFile("prompt.txt", prompt.content, False)])
    for name, files in inputs.items():
        write_files(directory / "inputs" / name, files)
    _write_json(directory / "task.json", public)
    return sources, _identity({"task": public, "sources": sources})


def _refuse_own_output(path, what):
    if STATE_DIRECTORY in path.parts:
        raise Invalid(f"{what}: {path} is output of this tool and cannot be an input")


def _inventory(files):
    return {"files": [file.identity() for file in files], "instructions": instructions(files)}


def _with_sandbox_mounts(blueprint, slots):
    """Add the places that the agent uses. Never replace something that is there."""
    environment = blueprint["environment"]
    if "linux/amd64" not in blueprint["blueprint"]["compatibility"]["platforms"]:
        raise Invalid("environment.blueprint: the sandbox needs the platform linux/amd64")
    for section in ("applications", "commands"):
        if AGENT in (environment.get(section) or {}):
            raise Invalid(f"environment.blueprint: environment.{section}.{AGENT} is reserved for the agent")
    places = {f"{AGENT}_{name}": (f"{RESERVED_DIRECTORY}/{name}", True) for name in WORK_DIRECTORIES}
    for name, slot in slots.items():
        places[f"{AGENT}_input_{name}"] = (slot["target"], slot["access"] == "fresh-writable-copy")
    docker = blueprint.get("docker") or {}
    mounts, realized = environment.get("mounts") or {}, docker.get("mounts") or {}
    if used := sorted(name for name in {*mounts, *realized} if name.startswith(f"{AGENT}_")):
        raise Invalid(f"environment.blueprint: mount names that start with {AGENT}_ are reserved: {', '.join(used)}")
    _check_own_mounts(mounts, realized, [PurePosixPath(RESERVED_DIRECTORY), *(PurePosixPath(target) for target, _ in places.values())])
    for name, (target, writable) in places.items():
        mounts[name] = {"target": target, "writable": writable, "update_policy": "preserve"}
        realized[name] = {"extends": f"environment.mounts.{name}", "mode": "managed-bind", "source": name}
    environment["mounts"] = mounts
    blueprint["docker"] = {**docker, "mounts": realized}
    return blueprint


def _check_own_mounts(mounts, realized, reserved):
    """Refuse a mount of the consumer that shares a place or its storage with the agent."""
    for name, mount in mounts.items():
        where = f"environment.blueprint: environment.mounts.{name}.target"
        target = _text(mount, "target", where) or f"/mnt/{name}"
        if "{{" in target:
            raise Invalid(f"{where}: an expression cannot be checked against the agent's directories; write the path")
        for place in reserved:
            if overlaps(PurePosixPath(os.path.normpath(target)), place):
                raise Invalid(f"{where}: {target} overlaps {place}, which the agent uses")
    for name, mount in realized.items():
        where = f"environment.blueprint: docker.mounts.{name}.source"
        source = _text(mount, "source", where)
        first = os.path.normpath(source).split("/")[0]
        if source and (mount or {}).get("mode") != "bind" and ("{{" in source or first == "." or first.startswith(f"{AGENT}_")):
            raise Invalid(f"{where}: {source!r} can be storage that the agent uses")


def _text(mount, key, where):
    """Read an optional text as Reploy does, without the space around it."""
    value = (mount or {}).get(key)
    if value is not None and not isinstance(value, str):
        raise Invalid(f"{where}: {value!r} must be text")
    return (value or "").strip()


def _software(reploy):
    """Name the exact programs that the result depends on."""
    try:
        with open(reploy, "rb") as stream:
            digest = hashlib.file_digest(stream, "sha256").hexdigest()
    except OSError as error:
        raise Invalid(f"reploy command {reploy}: {error.strerror}") from error
    names = ("reploy-agent-sandbox", "reploy-blueprint-schema", "hydra-core", "omegaconf", "PyYAML", "antlr4-python3-runtime")
    return {
        "python": platform.python_version(),
        "packages": {name: metadata.version(name) for name in names},
        "source_sha256": {name: _source_digest(name) for name in ("reploy_agent_sandbox", "reploy_blueprint_schema")},
        "reploy_sha256": digest,
    }


def _source_digest(package):
    """Tell development versions apart, which share one version number."""
    digest = hashlib.sha256()
    for file in sorted(Path(import_module(package).__file__).parent.glob("*.py")):
        digest.update(f"{file.name}\0{hashlib.sha256(file.read_bytes()).hexdigest()}\n".encode())
    return digest.hexdigest()


def _validate(reploy, blueprint):
    """Ask Reploy itself. It is the authority for blueprints."""
    try:
        done = subprocess.run(
            [reploy, "validate", str(blueprint)],
            stdin=subprocess.DEVNULL, capture_output=True, text=True, errors="replace", timeout=VALIDATE_SECONDS,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise Invalid(f"reploy validate did not finish: {error}") from error
    if done.returncode:
        raise Invalid(f"Reploy rejects the generated blueprint: {(done.stderr or done.stdout).strip()[-2000:]}")


def find_reploy(requested):
    found = shutil.which(requested)
    if found is None:
        raise Invalid(f"the reploy command {requested!r} was not found; install Reploy or use --reploy FILE")
    return os.path.realpath(found)


def _identity(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, ensure_ascii=False).encode()).hexdigest()


def _write(path, text):
    with open(path, "x", encoding="utf-8") as stream:
        stream.write(text)


def _write_json(path, value):
    _write(path, json.dumps(value, indent=2, ensure_ascii=False) + "\n")
