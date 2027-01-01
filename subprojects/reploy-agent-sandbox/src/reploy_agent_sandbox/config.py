"""Combine the consumer's YAML files with Hydra, as data only.

Every file and override is checked before Hydra or OmegaConf reads it. No check
runs consumer code, reads an environment variable or looks outside the selected
files.
"""

from contextlib import contextmanager
from dataclasses import dataclass
import importlib.util
import os
from pathlib import Path, PurePosixPath
import re
import resource
import tempfile

from hydra import compose, initialize_config_dir
from hydra.core.global_hydra import GlobalHydra
from hydra.core.override_parser.overrides_parser import OverridesParser
from hydra.core.override_parser.types import OverrideType
from hydra.errors import HydraException
from hydra.types import RunMode
from omegaconf import OmegaConf
from omegaconf.errors import OmegaConfBaseException
from omegaconf.grammar_parser import OmegaConfGrammarParser, parse
from omegaconf._utils import get_yaml_loader
import yaml

from . import settings as rules
from .capture import unsafe_text, read_file, write_files
from .errors import Invalid

BLUEPRINT_GROUP = "blueprint@environment.blueprint"
GROUPS = ("agent", "inputs", "outputs", "invocation", "vars", "task_defaults", "task")
MAX_FILES, MAX_FILE_BYTES, MAX_TOTAL_BYTES = 256, 2**20, 16 * 2**20
MAX_DEPTH, MAX_NODES, MAX_ALIASES = 64, 10_000, 100
MAX_MEMORY = 2 * 2**30
# Hydra and OmegaConf give these keys a meaning that can run code or move values.
RESERVED_KEYS = re.compile(r"_(target|args|recursive|convert|partial|global|group|here|name|package)_|hydra")
HELD_REFERENCE = ("${", "$\0{")  # no checked text has a NUL character
OPTION = re.compile(r"[A-Za-z][A-Za-z0-9_-]*")
QUOTED = re.compile(r"""'(\\.|[^'\\])*'|"(\\.|[^"\\])*"|\\.""")
# Plain text that stays text in OmegaConf but is a number or a date for Reploy.
REPLOY_VALUE = re.compile(
    r"[-+]?(\.[0-9_]+|_*[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9_]+)?|[-+]?0[xobXOB][0-9a-fA-F_]+|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}([Tt\s].*)?"
)


@dataclass(frozen=True)
class Composed:
    settings: dict  # complete and checked
    blueprint: dict  # exactly what the consumer wrote, with references filled in
    root: Path
    files: list
    loaded: list  # Hydra's own order
    overrides: list


def compose_settings(config, overrides):
    """Read, combine and check a configuration. Nothing outside it changes."""
    if importlib.util.find_spec("hydra_plugins") is not None:
        raise Invalid("this Python environment has Hydra plugins; install the sandbox in its own environment")
    config = Path(config)
    if config.suffix != ".yaml" or not OPTION.fullmatch(config.stem):
        raise Invalid(f"{config}: the configuration must be a .yaml file with a plain name")
    root = config.parent.resolve()
    values, changed = _check_overrides(overrides)
    files, selected = _capture(root, config.name, changed)
    wanted = values + [f"{group}={option}" if option else f"~{group}" for group, option in changed.items() if option or selected[group]]
    try:
        with _memory_limit(), tempfile.TemporaryDirectory(prefix="reploy-agent-sandbox-") as private:
            copy = Path(private) / "config"
            write_files(copy, files)
            with initialize_config_dir(config_dir=str(copy), version_base="1.3", job_name="reploy_agent_sandbox"):
                full = compose(config.stem, overrides=wanted)
                kept = [text for text in wanted if not re.match(r"\+\+task\.|~?task(=|$)", text)]
                without = ["~task"] if selected.get("task") else []
                consumer = compose(config.stem, overrides=[*kept, *without])
                loaded = _loaded(config.stem, wanted)
            settings, blueprint = _finish(full, consumer)
    except MemoryError as error:
        raise Invalid("configuration: its references need too much memory") from error
    except (HydraException, OmegaConfBaseException, yaml.YAMLError, ValueError, RecursionError) as error:
        raise Invalid(f"configuration: {_reason(error)}") from error
    return Composed(settings, blueprint, root, files, loaded, list(overrides))


@contextmanager
def _memory_limit():
    """Stop references that grow without end before they fill the machine."""
    soft, hard = resource.getrlimit(resource.RLIMIT_AS)
    limits = [limit for limit in (soft, hard, MAX_MEMORY) if limit != resource.RLIM_INFINITY]
    resource.setrlimit(resource.RLIMIT_AS, (min(limits), hard))
    try:
        yield
    finally:
        resource.setrlimit(resource.RLIMIT_AS, (soft, hard))


def _replace_text(value, old, new):
    """Copy plain data and replace old in every text."""
    if isinstance(value, dict):
        return {_replace_text(key, old, new): _replace_text(item, old, new) for key, item in value.items()}
    if isinstance(value, list):
        return [_replace_text(item, old, new) for item in value]
    return value.replace(old, new) if isinstance(value, str) else value


def _reason(error):
    """Keep the message and the name of the setting. Drop the library's internals."""
    lines = [line.strip() for line in str(error).splitlines()]
    text = " ".join(line for line in lines if line and not line.startswith(("object_type", "reference_type")))
    return text[:1000] or type(error).__name__


def _loaded(name, overrides):
    found = GlobalHydra.instance().config_loader().compute_defaults_list(name, overrides, RunMode.RUN)
    return [
        {"file": f"{entry.config_path}.yaml", "package": entry.package}
        for entry in found.defaults
        if entry.config_path is not None and not entry.config_path.startswith("hydra/")
    ]


def _finish(full, consumer):
    """Put the task on top of the frozen consumer settings, then check all of it."""
    OmegaConf.set_struct(full, False)
    task = full.pop("task", None)
    OmegaConf.set_struct(consumer, False)
    consumer.pop("task", None)
    if OmegaConf.to_container(full) != OmegaConf.to_container(consumer):
        raise Invalid("the selected task changes settings outside 'task'")
    # Hydra removes quotes and backslashes, so check the text again before it is used.
    _check_value(OmegaConf.to_container(full), "configuration")
    if task is not None:
        _check_value(OmegaConf.to_container(task), "task")
    # Without the task, a consumer value that refers to it has no target and fails.
    frozen = OmegaConf.to_container(consumer, resolve=True)
    defaults = frozen.get("task_defaults")
    if defaults is not None:
        OmegaConf.merge(OmegaConf.structured(rules.Task), _replace_text(defaults, *HELD_REFERENCE))
    if task is not None:
        allowed = frozen.get("task_fields") or []
        if denied := sorted(set(task) - set(allowed)):
            raise Invalid(f"task: {', '.join(map(str, denied))} is not in task_fields")
        full.task = OmegaConf.merge(full.get("task_defaults") or {}, task)
    authored = OmegaConf.to_container(full, resolve=True)
    # All references are filled in. Hide literal ${ text, or this check would read it again.
    checked = OmegaConf.merge(OmegaConf.structured(rules.Settings), _replace_text(authored, *HELD_REFERENCE))
    if missing := sorted(OmegaConf.missing_keys(checked)):
        raise Invalid(f"required settings are missing: {', '.join(missing)}")
    settings = _replace_text(OmegaConf.to_container(checked), *reversed(HELD_REFERENCE))
    rules.check(settings)
    return settings, authored["environment"]["blueprint"]


def _check_overrides(overrides):
    """Return the value overrides for Hydra, and the last option of each changed group."""
    try:
        parsed = OverridesParser.create().parse_overrides(list(overrides))
    except (HydraException, ValueError, RecursionError) as error:
        raise Invalid(f"override: {_reason(error)}") from error
    values, groups = [], {}
    for text, override in zip(overrides, parsed):
        where, key, value = f"override {text!r}", override.key_or_group, text.partition("=")[2]
        if override.type != OverrideType.CHANGE or override.is_sweep_override():
            raise Invalid(f"{where}: only key=value is supported, without +, ~ or a list of runs")
        if any(RESERVED_KEYS.fullmatch(part) for part in re.split(r"[./]", key)):
            raise Invalid(f"{where}: {key} is reserved")
        if override.package is not None:
            key = f"{key}@{override.package}"
        if key == BLUEPRINT_GROUP or key in GROUPS:
            if value != "null" and not OPTION.fullmatch(value):
                raise Invalid(f"{where}: select one option by its plain name, or null")
            groups[key] = None if value == "null" else value
            continue
        if override.package is not None:
            raise Invalid(f"{where}: use {BLUEPRINT_GROUP}=OPTION to select a blueprint")
        if "(" in QUOTED.sub("", value):
            raise Invalid(f"{where}: functions are not supported; put text with brackets in quotes")
        _check_override_value(value, override.value(), where)
        values.append(f"++{text}")  # also sets a value that is only a default so far
    return values, groups


def _check_override_value(text, value, where):
    if isinstance(value, (list, dict)):
        # The original text of a nested number is not available for a comparison.
        pending = [value]
        while pending:
            item = pending.pop()
            if isinstance(item, dict):
                pending += [*item, *item.values()]
            elif isinstance(item, list):
                pending += item
            elif item is not None and not isinstance(item, str):
                raise Invalid(f"{where}: a list or mapping here can hold only text; put other values in a file")
        _check_value(value, where)
    else:
        _check_value(value, where)
        _check_plain(text, value, where)


def _capture(root, primary, changed):
    """Read the main file and the directories of the groups that it selects."""
    main = _read_config(root, PurePosixPath(primary))
    selected = _check_file(main, primary=True)
    files = [main]
    for group, option in changed.items():
        if group not in selected:
            raise Invalid(f"override {group}={option}: first name the group in defaults, for example '- {group}: null'")
    # Hydra also reads the file of a default that an override removes.
    for group, option in {**selected, **{group: option for group, option in changed.items() if option}}.items():
        files += _read_group(root, PurePosixPath(group.partition("@")[0]), option, MAX_FILES - len(files))
    if sum(len(file.content) for file in files) > MAX_TOTAL_BYTES:
        raise Invalid(f"the configuration files are larger than {MAX_TOTAL_BYTES} bytes together")
    return files, selected


def _read_group(root, group, option, remaining):
    if option is None:
        return []
    try:
        names = sorted(entry.name for entry in os.scandir(root / group) if entry.name.endswith(".yaml"))
    except OSError as error:
        raise Invalid(f"configuration group {group}: {error.strerror}") from error
    if len(names) > remaining:
        raise Invalid(f"more than {MAX_FILES} configuration files")
    files = [_read_config(root, group / name) for name in names]
    wanted = {option: "the selection"}
    for file in files:
        wanted |= dict.fromkeys(_check_file(file, primary=False), file.path)
    for name, source in wanted.items():
        if f"{name}.yaml" not in names:
            found = ", ".join(name.removesuffix(".yaml") for name in names) or "no options"
            raise Invalid(f"{source}: {group} has no option {name!r}; it has {found}")
    return files


def _read_config(root, path):
    return read_file(root, path, MAX_FILE_BYTES, "configuration")


def _check_file(file, primary):
    """Check one YAML file as plain nodes. Return the options that it selects."""
    try:
        text = file.content.decode("utf-8")
    except UnicodeDecodeError as error:
        raise Invalid(f"{file.path}: the file must be UTF-8") from error
    # Hydra reads these comments as settings, and splits lines in the same way.
    for line in text.splitlines():
        if re.match(r"\s*#\s*@", line):
            raise Invalid(f"{file.path}: a comment at the start cannot begin with @, because Hydra gives it a meaning")
        if line.strip() and not line.strip().startswith("#"):
            break
    try:
        _check_events(text, file.path)
        node = yaml.compose(text, Loader=yaml.BaseLoader)
        if not isinstance(node, yaml.MappingNode):
            raise Invalid(f"{file.path}: the file must contain a mapping")
        _check_node(node, file.path)
    except (yaml.YAMLError, ValueError, RecursionError) as error:
        raise Invalid(f"{file.path}: {_reason(error)}") from error
    for key, value in node.value:
        if key.value == "defaults":
            return _check_defaults(value, file.path, primary)
    return {}


def _check_events(text, where):
    """Limit size and nesting before any part of the file is built."""
    depth = nodes = aliases = documents = 0
    anchored = []  # the depth of each open node that has an anchor
    for event in yaml.parse(text, Loader=yaml.SafeLoader):
        if isinstance(event, yaml.DocumentStartEvent):
            documents += 1
        elif isinstance(event, yaml.AliasEvent):
            aliases += 1
            if anchored:
                raise Invalid(f"{where}: an alias inside an anchored value is not supported")
        elif isinstance(event, yaml.NodeEvent):
            nodes += 1
            if event.tag is not None:
                raise Invalid(f"{where}:{event.start_mark.line + 1}: YAML tags are not supported")
            if not isinstance(event, yaml.ScalarEvent):
                depth += 1
                if event.anchor:
                    anchored.append(depth)
        elif isinstance(event, yaml.CollectionEndEvent):
            if anchored and anchored[-1] == depth:
                anchored.pop()
            depth -= 1
        if depth > MAX_DEPTH or nodes > MAX_NODES or aliases > MAX_ALIASES or documents > 1:
            raise Invalid(
                f"{where}: a file can have one document, {MAX_DEPTH} levels, {MAX_NODES} values and {MAX_ALIASES} aliases"
            )


def _check_node(node, where):
    place = f"{where}:{node.start_mark.line + 1}"
    if isinstance(node, yaml.ScalarNode):
        _check_text(node.value, place)
        if node.style is None:
            _check_plain(node.value, yaml.load(node.value, Loader=get_yaml_loader()), place)
    elif isinstance(node, yaml.SequenceNode):
        for item in node.value:
            _check_node(item, where)
    else:
        seen = set()
        for key, value in node.value:
            if not isinstance(key, yaml.ScalarNode) or key.value in seen:
                raise Invalid(f"{where}:{key.start_mark.line + 1}: every key must be text and can be used once")
            if key.value == "<<" or RESERVED_KEYS.fullmatch(key.value):
                raise Invalid(f"{where}:{key.start_mark.line + 1}: the key {key.value} is reserved")
            seen.add(key.value)
            _check_node(key, where)
            _check_node(value, where)


def _check_plain(text, value, where):
    """Refuse plain text that OmegaConf and Reploy do not read and write in the same way."""
    if isinstance(value, (bool, int, float)):
        if text not in (_written(value), _written(value).capitalize()):
            raise Invalid(f'{where}: write "{text}" in quotes if it is text, or {_written(value)} if it is a value')
    elif isinstance(value, str) and REPLOY_VALUE.fullmatch(text):
        raise Invalid(f'{where}: write "{text}" in quotes if it is text, or as a plain decimal number')


def _written(value):
    return yaml.safe_dump(value).split("\n")[0]


def _check_text(text, where):
    """Refuse control characters, and ${name:...}, which can run code or read the environment."""
    if unsafe_text(text):
        raise Invalid(f"{where}: the text has a character that is not allowed")
    if "${" not in text:
        return
    try:
        pending = [parse(text)]
    except OmegaConfBaseException as error:
        raise Invalid(f"{where}: {error}") from error
    while pending:
        part = pending.pop()
        if isinstance(part, OmegaConfGrammarParser.InterpolationResolverContext):
            raise Invalid(f"{where}: only references such as ${{vars.name}} are supported, not {part.getText()}")
        pending += getattr(part, "children", None) or []


def _check_value(value, where):
    """Check every text in plain data."""
    pending = [value]
    while pending:
        item = pending.pop()
        if isinstance(item, dict):
            pending += [*item, *item.values()]
        elif isinstance(item, list):
            pending += item
        elif isinstance(item, str):
            _check_text(item, where)


def _check_defaults(node, where, primary):
    """Allow plain options of known groups, and plain options inside a group."""
    wanted = "- _self_, - GROUP: OPTION" if primary else "- _self_ and - OPTION"
    if not isinstance(node, yaml.SequenceNode):
        raise Invalid(f"{where}: defaults must be a list")
    options = {}
    for item in node.value:
        place = f"{where}:{item.start_mark.line + 1}"
        if isinstance(item, yaml.ScalarNode):
            option = item
        elif primary and isinstance(item, yaml.MappingNode) and len(item.value) == 1:
            key, option = item.value[0]
            if key.value != BLUEPRINT_GROUP and key.value not in GROUPS:
                raise Invalid(f"{place}: unknown group {key.value!r}; use {BLUEPRINT_GROUP} or {', '.join(GROUPS)}")
            if isinstance(option, yaml.ScalarNode) and option.style is None and option.value == "null":
                options[key.value] = None
                continue
        else:
            raise Invalid(f"{place}: defaults supports only {wanted}")
        if not isinstance(option, yaml.ScalarNode):
            raise Invalid(f"{place}: select one option")
        if option.value != "_self_" and (not OPTION.fullmatch(option.value) or (primary and option is item)):
            raise Invalid(f"{place}: defaults supports only {wanted}")
        if option.value != "_self_":
            options[key.value if primary else option.value] = option.value
    return options
