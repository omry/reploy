"""The settings that a consumer writes, and the rules that need no file access."""

from dataclasses import dataclass, field, fields
from pathlib import PurePosixPath
import re
from typing import Any, Dict, List, Optional

from reploy_blueprint_schema import MISSING, Blueprint

from .capture import relative_path
from .errors import Invalid

AGENT_CLIS = ("codex", "claude", "antigravity")
ACCESS = ("read-only", "fresh-writable-copy")
NAME = re.compile(r"[a-z][a-z0-9_]*")
ENVIRONMENT_NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
# The sandbox or the agent program owns these names.
RESERVED_ENVIRONMENT = re.compile(
    r"(HOME|PATH|USER|LOGNAME|SHELL|TMPDIR|(LD|DYLD|XDG|REPLOY|CODEX|CLAUDE|ANTHROPIC|OPENAI|GEMINI|GOOGLE|ANTIGRAVITY)_.*)"
)
RESERVED_DIRECTORY = "/sandbox"


@dataclass
class Agent:
    cli: str = MISSING
    version: str = MISSING


@dataclass
class EnvironmentSettings:
    blueprint: Blueprint = field(default_factory=Blueprint)


@dataclass
class InputSlot:
    """A place in the container. Each task supplies the files for it."""

    target: str = MISSING
    access: str = "read-only"


@dataclass
class Skill:
    source: str = MISSING
    manifest: str = MISSING
    protected: bool = True


@dataclass
class Outputs:
    files: List[str] = field(default_factory=list)
    workspace_patch: bool = False


@dataclass
class InvocationPolicy:
    env_allowlist: List[str] = field(default_factory=list)


@dataclass
class Model:
    name: str = MISSING
    effort: Optional[str] = None


@dataclass
class Limits:
    wall_seconds: int = MISSING
    captured_output_bytes: int = MISSING


@dataclass
class Invocation:
    cwd: Optional[str] = None
    env: Dict[str, str] = field(default_factory=dict)


@dataclass
class InputSource:
    source: str = MISSING
    manifest: str = MISSING


@dataclass
class Task:
    task_file: str = MISSING
    model: Model = field(default_factory=Model)
    backend: str = MISSING
    limits: Limits = field(default_factory=Limits)
    inputs: Dict[str, InputSource] = field(default_factory=dict)
    invocation: Invocation = field(default_factory=Invocation)
    task_id: Optional[str] = None
    case_id: Optional[str] = None


@dataclass
class Settings:
    schema_version: int = MISSING
    agent: Agent = field(default_factory=Agent)
    environment: EnvironmentSettings = field(default_factory=EnvironmentSettings)
    inputs: Dict[str, InputSlot] = field(default_factory=dict)
    skills: List[Skill] = field(default_factory=list)
    outputs: Outputs = field(default_factory=Outputs)
    invocation: InvocationPolicy = field(default_factory=InvocationPolicy)
    vars: Dict[str, Any] = field(default_factory=dict)
    task_root: str = "."  # a task can use only files below this directory
    task_fields: List[str] = field(default_factory=list)
    task_defaults: Any = None  # a partial Task, below the selected task
    task: Optional[Task] = None


def container_directory(text, what):
    path = PurePosixPath(text)
    if not text.startswith("/") or text.startswith("//") or str(path) != text or ".." in path.parts or text == "/" or "{{" in text:
        raise Invalid(f"{what}: {text!r} must be a normal absolute directory in the container")
    return path


def overlaps(one, other):
    return one == other or one in other.parents or other in one.parents


def check(settings):
    """Check a complete settings mapping that already has the right structure."""
    if settings["schema_version"] != 1:
        raise Invalid("schema_version must be 1")
    agent = settings["agent"]
    if agent["cli"] not in AGENT_CLIS:
        raise Invalid(f"agent.cli must be one of {', '.join(AGENT_CLIS)}")
    if not re.fullmatch(r"[0-9][0-9A-Za-z.+-]*", agent["version"]):
        raise Invalid("agent.version must be one exact version, for example 1.2.3")
    _check_slots(settings["inputs"])
    for name in settings["invocation"]["env_allowlist"]:
        if not ENVIRONMENT_NAME.fullmatch(name) or RESERVED_ENVIRONMENT.fullmatch(name.upper()):
            raise Invalid(f"invocation.env_allowlist: {name!r} is not a free environment variable name")
    known = {item.name for item in fields(Task)}
    if unknown := sorted(set(settings["task_fields"]) - known):
        raise Invalid(f"task_fields: {', '.join(unknown)} is not one of {', '.join(sorted(known))}")
    for name in settings["outputs"]["files"]:
        relative_path(name, "outputs.files")
    if settings["task"] is not None:
        _check_task(settings)


def _check_slots(slots):
    used = {"the sandbox": PurePosixPath(RESERVED_DIRECTORY)}
    for name, slot in slots.items():
        if not NAME.fullmatch(name):
            raise Invalid(f"inputs: {name!r} must start with a small letter and have only small letters, digits and _")
        if slot["access"] not in ACCESS:
            raise Invalid(f"inputs.{name}.access must be {' or '.join(ACCESS)}")
        target = container_directory(slot["target"], f"inputs.{name}.target")
        for other, directory in used.items():
            if overlaps(target, directory):
                raise Invalid(f"inputs.{name}.target: {target} overlaps {directory}, which belongs to {other}")
        used[f"inputs.{name}"] = target


def _check_task(settings):
    task, slots = settings["task"], settings["inputs"]
    for name in ("wall_seconds", "captured_output_bytes"):
        if task["limits"][name] <= 0:
            raise Invalid(f"task.limits.{name} must be more than 0")
    for name, text in (("backend", task["backend"]), ("model.name", task["model"]["name"])):
        if not text.strip():
            raise Invalid(f"task.{name} must not be empty")
    if set(task["inputs"]) != set(slots):
        raise Invalid(f"task.inputs must name exactly the declared inputs: {', '.join(sorted(slots)) or 'none'}")
    denied = sorted(set(task["invocation"]["env"]) - set(settings["invocation"]["env_allowlist"]))
    if denied:
        raise Invalid(f"task.invocation.env: {', '.join(denied)} is not in invocation.env_allowlist")
    writable = [slot["target"] for slot in slots.values() if slot["access"] == "fresh-writable-copy"]
    if task["invocation"]["cwd"] is None:
        if len(writable) != 1:
            raise Invalid("task.invocation.cwd is required unless there is exactly one writable input")
        task["invocation"]["cwd"] = writable[0]
    directory = container_directory(task["invocation"]["cwd"], "task.invocation.cwd")
    if not any(directory == PurePosixPath(slot["target"]) or PurePosixPath(slot["target"]) in directory.parents for slot in slots.values()):
        raise Invalid(f"task.invocation.cwd: {directory} is not inside a declared input")
