"""What the types and OmegaConf check, and what stays for Reploy to decide."""

from pathlib import Path
import runpy
import subprocess
import sys

from omegaconf import OmegaConf
from omegaconf.errors import OmegaConfBaseException
import pytest

import reploy_blueprint_schema as schema

from conftest import blueprint


def test_the_types_need_no_library():
    code = "import sys; import reploy_blueprint_schema as s; s.Blueprint(); print(any(m in sys.modules for m in ('omegaconf', 'yaml', 'hydra')))"
    assert subprocess.run([sys.executable, "-c", code], check=True, capture_output=True, text=True).stdout.strip() == "False"


def test_example_writes_only_authored_fields(reploy):
    example = Path(__file__).resolve().parents[1] / "examples" / "omegaconf_usage.py"
    text = runpy.run_path(str(example))["build"]()
    assert OmegaConf.to_container(OmegaConf.create(text)) == {
        "blueprint": {"schema": 1, "version": "0.1.0", "compatibility": {"platforms": ["linux/amd64"]}},
        "environment": {
            "id": "example-variant",
            "base": {"image": "debian:13"},
            "install": {"success": {"lines": ["installed in {{ reploy.scope }} scope"]}},
        },
    }
    reploy(text)


def test_required_fields_are_marked():
    empty = OmegaConf.structured(schema.Blueprint)
    assert OmegaConf.missing_keys(empty) == {
        "blueprint.schema",
        "blueprint.version",
        "blueprint.compatibility.platforms",
        "environment.id",
        "environment.base.image",
    }


@pytest.mark.parametrize(
    "environment",
    [
        {"mispelled": 1},
        {"runtime": {"network": {"publik": "allow"}}},
        {"commands": {"run": {"executable": "a.b", "argc": []}}},
        {"runtime": {"identity_policy": {"schema": 1, "users": {}, "groups": {}, "roles": {"app": {"uid": 1}}}}},
        {"mounts": ["data"]},
        {"mounts": {"data": "/data"}},
        {"packages": {"os": "bash"}},
        {"settings": {"run_history": {"limit": "many"}}},
    ],
)
def test_wrong_structure_fails_early_and_in_reploy(environment, emit, reploy):
    document = blueprint(**environment)
    with pytest.raises(OmegaConfBaseException):
        emit(document)
    reploy(OmegaConf.to_yaml(OmegaConf.create(document)), accepted=False)


APP = {"executables": {"run": {"source": "os", "binary": "bash"}}}


def app(packages):
    return blueprint(applications={"shell": {"packages": packages, **APP}})


BASH = {"package": "bash", "exports": {"bash": {"executable": "/usr/bin/bash"}}}


def mounted(**mount):
    document = blueprint(
        vars={"flag": True},
        mounts={"data": {"target": "/data", "update_policy": "preserve", **mount}},
    )
    document["docker"] = {"mounts": {"data": {"extends": "environment.mounts.data", "mode": "managed-bind", "source": "data"}}}
    return document


def served(port):
    document = app({"os": [BASH]})
    document["environment"]["commands"] = {"serve": {"executable": "shell.run"}}
    document["environment"]["workload"] = {"command": "serve", "endpoints": {"http": {"scheme": "http", "port": port}}}
    endpoint = {"extends": "environment.workload.endpoints.http", "publish": {"staging": 18080, "deployed": 19080}}
    document["docker"] = {"workload": {"endpoints": {"http": endpoint}}}
    return document


@pytest.mark.parametrize(
    "good, bad",
    [(lambda: mounted(writable=True), lambda: mounted(writable=["yes"])), (lambda: served(8080), lambda: served({"number": 1}))],
    ids=["writable", "port"],
)
def test_wrong_shape_of_a_value_fails_early_and_in_reploy(good, bad, emit, reploy):
    reploy(emit(good()))
    with pytest.raises(OmegaConfBaseException):
        emit(bad())
    reploy(OmegaConf.to_yaml(OmegaConf.create(bad())), accepted=False)


def policy(users, **runtime):
    return blueprint(
        applications={"shell": {"packages": {"os": [BASH]}, "executables": {"run": {**APP["executables"]["run"], "role": "app"}}}},
        runtime={
            **runtime,
            "identity_policy": {"schema": 1, "users": users, "groups": {"worker": 200}, "roles": {"app": {"user": "worker"}}},
        },
    )


@pytest.mark.parametrize(
    "accepted, document",
    [
        # Packages: a name or a mapping.
        (True, app({"os": [BASH, "curl"]})),
        (False, app({"os": [BASH, 5]})),
        (False, app({"os": [BASH, ["curl"]]})),
        (False, app({"os": [{**BASH, "pin": "1"}]})),
        # Tools: a string or a mapping. Null is not the same as an omitted list.
        (False, app({"os": [BASH], "tools": None})),
        (True, app({"os": [BASH], "tools": ["tool:bash==5.2.37~1"]})),
        (True, app({"os": [BASH], "tools": [{"tool": "bash", "version": "==5.2.37~1"}]})),
        (False, app({"os": [BASH], "tools": [{"tool": "bash", "versions": "1"}]})),
        (False, app({"os": [BASH], "tools": [{"tool": "bash", "select": {}}]})),
        (False, app({"os": [BASH], "tools": [5]})),
        # A boolean or an expression.
        (True, mounted()),
        (True, mounted(writable=True)),
        (True, mounted(writable=None)),
        (True, mounted(writable="{{ flag }}")),
        (False, mounted(writable="true")),
        (False, mounted(writable="{{ unknown }}")),
        # Policy users: a UID or a mapping.
        (True, policy({"worker": 200})),
        (True, policy({"worker": {"uid": 200}})),
        (False, policy({"worker": "200"})),
        (False, policy({"worker": {"uid": 200, "shell": "/bin/sh"}})),
        # Empty and null values.
        (False, policy({"worker": 200}, user=None)),
        (True, mounted(target=None)),
        (True, blueprint(runtime=None, mounts=None, applications={}, vars={})),
        (True, blueprint(runtime={"user": None})),
        (False, blueprint(runtime={"identity_policy": None})),
        (False, blueprint(settings=None)),
        (False, blueprint(settings={"run_history": None})),
        (False, blueprint(settings={"run_history": {"max_age": None}})),
        # OmegaConf would convert this text. Reploy sees what the author wrote.
        (False, blueprint(settings={"run_history": {"limit": "5"}})),
    ],
)
def test_reploy_decides_about_flexible_and_empty_values(accepted, document, emit, reploy):
    text = emit(document)
    assert OmegaConf.to_container(OmegaConf.create(text)) == document
    reploy(text, accepted=accepted)


def test_omegaconf_changes_plain_text_that_looks_like_a_value(emit, reploy):
    read = lambda text: OmegaConf.to_container(OmegaConf.create(text))
    reploy(emit(blueprint(**read("allow_concurrent: 'yes'"))))
    assert "allow_concurrent" in reploy(emit(blueprint(**read("allow_concurrent: yes"))), accepted=False)
    plain = read("[yes, 1.10, 010]")
    assert plain == [True, 1.1, 8]
    assert read("['yes', '1.10', '010']") == ["yes", "1.10", "010"]
    document = app({"os": [BASH]})
    document["environment"]["commands"] = {"say": {"executable": "shell.run", "argv": plain}}
    reploy(emit(document))  # accepted, with the changed arguments


def test_escaped_dollar_text_is_kept(emit, reploy):
    text = emit(blueprint(install={"success": {"lines": [r"\${HOME} {{ environment.id }}"]}}))
    assert "- ${HOME} {{ environment.id }}" in text
    reploy(text)
