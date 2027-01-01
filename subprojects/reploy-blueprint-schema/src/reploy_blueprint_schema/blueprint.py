"""The input syntax of a Reploy blueprint as plain dataclasses.

The types describe structure only. They need no library and they validate
nothing by themselves. Reploy decides what a blueprint means and whether it is
valid: run ``reploy validate`` on the YAML that you write.

* An optional field defaults to ``None``. That means "not set here". It is not
  Reploy's default value. Leave such a field out of your own data. Do not write
  null: Reploy rejects null in some places.
* ``MISSING`` marks a field that Reploy requires. OmegaConf reports it if you read
  the field before you set it.
* ``{{ ... }}`` strings are Reploy expressions. Keep them as they are.
* ``Any`` marks the few places where Reploy accepts several forms. The comment
  next to the field names them.
"""

from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional, Union

MISSING: Any = "???"  # the marker that OmegaConf uses


@dataclass
class Compatibility:
    platforms: List[str] = MISSING  # for example linux/amd64


@dataclass
class Metadata:
    schema: int = MISSING  # the blueprint format, always 1
    version: str = MISSING  # the version of this blueprint
    requires_reploy: Optional[str] = None  # for example ">=0.8.0"
    compatibility: Compatibility = field(default_factory=Compatibility)


@dataclass
class ExecutableExport:
    executable: str = MISSING  # absolute path in the image


@dataclass
class APTPackageRequest:
    """The mapping form of one entry in an ``os`` package list."""

    package: str = MISSING
    exports: Optional[Dict[str, ExecutableExport]] = None


@dataclass
class CommandRequirement:
    command: str = MISSING
    version: Optional[str] = None
    supplier: Optional[str] = None


@dataclass
class ToolRequest:
    """The mapping form of one entry in a ``tools`` list."""

    tool: str = MISSING
    version: Optional[str] = None
    definition_revision: Optional[Union[int, str]] = None
    binding: Any = None  # a string or a list of strings
    select: Optional[Dict[str, Any]] = None  # each value: a string or a list of strings


@dataclass
class PythonPackages:
    requirements: List[str] = MISSING
    interpreter: Optional[CommandRequirement] = None  # not inside an application option


@dataclass
class EnvironmentPackages:
    os: Optional[List[Any]] = None  # package names or APTPackageRequest mappings


@dataclass
class ApplicationPackages:
    os: Optional[List[Any]] = None  # package names or APTPackageRequest mappings
    python: Optional[PythonPackages] = None
    tools: Optional[List[Any]] = None  # "tool:..." strings or ToolRequest mappings


@dataclass
class ApplicationOption:
    description: str = MISSING
    packages: ApplicationPackages = field(default_factory=ApplicationPackages)  # without tools


@dataclass
class Executable:
    source: str = MISSING  # os or python
    binary: str = MISSING
    role: Optional[str] = None  # a role from runtime.identity_policy
    order: Optional[List[str]] = None  # binary, prefix, command, forwarded, suffix
    argv_prefix: Optional[List[str]] = None
    argv_suffix: Optional[List[str]] = None


@dataclass
class Application:
    packages: Optional[ApplicationPackages] = None
    options: Optional[Dict[str, ApplicationOption]] = None
    executables: Optional[Dict[str, Executable]] = None


@dataclass
class Base:
    image: str = MISSING
    exports: Optional[Dict[str, ExecutableExport]] = None


@dataclass
class Network:
    """Network access of every command in the environment."""

    public: Optional[str] = None  # allow or deny
    local: Optional[str] = None  # allow or deny
    ambiguous: Optional[str] = None  # allow or require-both


@dataclass
class MappingInterval:
    container_start: Union[int, str] = MISSING
    host_start: Union[int, str] = MISSING
    count: Union[int, str] = MISSING


@dataclass
class IdentityMapping:
    schema: int = MISSING  # always 1
    profile: str = MISSING  # exact, bounded or an expression
    uids: List[MappingInterval] = MISSING
    gids: List[MappingInterval] = MISSING


@dataclass
class IdentityPolicyUser:
    """The mapping form of one user in an identity policy."""

    uid: int = MISSING
    full_name: Optional[str] = None
    primary_group: Optional[str] = None
    supplementary_groups: Optional[List[str]] = None


@dataclass
class IdentityPolicyRole:
    user: str = MISSING
    capabilities: Optional[List[str]] = None


@dataclass
class IdentityPolicy:
    schema: int = MISSING  # always 1
    users: Dict[str, Any] = MISSING  # a UID or an IdentityPolicyUser mapping
    groups: Dict[str, int] = MISSING
    roles: Dict[str, IdentityPolicyRole] = MISSING


@dataclass
class Runtime:
    # Normally leave the user out. Reploy then supplies the runtime account.
    user: Optional[str] = None
    network: Optional[Network] = None
    identity_mapping: Optional[IdentityMapping] = None
    identity_policy: Optional[IdentityPolicy] = None


@dataclass
class RunHistorySettings:
    limit: Optional[int] = None
    max_age: Optional[str] = None  # for example 30d or 1d12h


@dataclass
class Settings:
    run_history: Optional[RunHistorySettings] = None


@dataclass
class Terminal:
    color_env: Optional[str] = None


@dataclass
class Mount:
    update_policy: str = MISSING  # preserve, replace or unmanaged
    target: Optional[str] = None
    writable: Optional[Union[bool, str]] = None  # a boolean or an expression


@dataclass
class CommandMount:
    writable: Union[bool, str] = MISSING  # a boolean or an expression


@dataclass
class Command:
    executable: str = MISSING  # APPLICATION.EXECUTABLE
    trigger: Optional[List[str]] = None
    native_command: Optional[Union[bool, str]] = None  # a boolean or an expression
    deployed_command: Optional[Union[bool, str]] = None  # a boolean or an expression
    forward_flags: Optional[List[str]] = None
    argv: Optional[List[str]] = None
    order: Optional[List[str]] = None  # binary, prefix, command, forwarded, suffix
    mounts: Optional[Dict[str, CommandMount]] = None


@dataclass
class Readiness:
    path: str = MISSING
    timeout: Optional[str] = None
    interval: Optional[str] = None
    tls_verify: Optional[Union[bool, str]] = None  # a boolean or an expression


@dataclass
class Endpoint:
    scheme: str = MISSING
    port: Union[int, str] = MISSING  # a number or an expression
    readiness: Optional[Readiness] = None


@dataclass
class Requirements:
    endpoints: Optional[List[str]] = None


@dataclass
class Action:
    environment: List[str] = MISSING  # a command trigger with its arguments


@dataclass
class Step:
    requires: Optional[Requirements] = None
    actions: Optional[List[Action]] = None


@dataclass
class RuntimeEvents:
    before_start: Optional[List[Step]] = None
    after_start: Optional[List[Step]] = None
    before_stop: Optional[List[Step]] = None
    after_stop: Optional[List[Step]] = None


@dataclass
class Workload:
    command: str = MISSING  # a name from environment.commands
    endpoints: Optional[Dict[str, Endpoint]] = None
    runtime: Optional[RuntimeEvents] = None


@dataclass
class InstallTarget:
    default_path: Optional[str] = None
    default_paths: Optional[Dict[str, str]] = None  # for example linux or system.linux


@dataclass
class SystemAccount:
    user: Optional[str] = None
    group: Optional[str] = None
    on_missing: Optional[str] = None  # for example create


@dataclass
class SystemInstall:
    account: Optional[SystemAccount] = None


@dataclass
class InstallSuccess:
    lines: Optional[List[str]] = None


@dataclass
class Install:
    target: Optional[InstallTarget] = None
    system: Optional[SystemInstall] = None
    after_install: Optional[List[Step]] = None
    success: Optional[InstallSuccess] = None


@dataclass
class Environment:
    id: str = MISSING
    base: Base = field(default_factory=Base)
    control_script: Optional[str] = None
    vars: Optional[Dict[str, Any]] = None  # your own YAML values
    packages: Optional[EnvironmentPackages] = None
    applications: Optional[Dict[str, Application]] = None
    allow_concurrent: Optional[str] = None  # "yes", "no" or auto; quote yes and no
    runtime: Optional[Runtime] = None
    settings: Optional[Settings] = None
    terminal: Optional[Terminal] = None
    install: Optional[Install] = None
    mounts: Optional[Dict[str, Mount]] = None
    commands: Optional[Dict[str, Command]] = None
    workload: Optional[Workload] = None


@dataclass
class DockerMount:
    extends: str = MISSING  # environment.mounts.NAME
    mode: str = MISSING  # managed-bind, bind, volume or tmpfs
    source: Optional[str] = None
    name: Optional[str] = None


@dataclass
class DockerBind:
    address: Optional[str] = None


@dataclass
class DockerPublish:
    staging: Union[int, str] = MISSING  # a number or an expression
    deployed: Union[int, str] = MISSING  # a number or an expression
    address: Optional[str] = None


@dataclass
class DockerEndpoint:
    extends: str = MISSING  # environment.workload.endpoints.NAME
    publish: DockerPublish = field(default_factory=DockerPublish)
    bind: Optional[DockerBind] = None


@dataclass
class DockerWorkload:
    restart: Optional[str] = None
    endpoints: Optional[Dict[str, DockerEndpoint]] = None


@dataclass
class Docker:
    mounts: Optional[Dict[str, DockerMount]] = None
    workload: Optional[DockerWorkload] = None


@dataclass
class Blueprint:
    """A complete blueprint document."""

    blueprint: Metadata = field(default_factory=Metadata)
    environment: Environment = field(default_factory=Environment)
    docker: Optional[Docker] = None
