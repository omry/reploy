"""The types and the YAML that OmegaConf writes agree with the real `reploy validate`."""

import dataclasses
import typing

from omegaconf import OmegaConf
import pytest

import reploy_blueprint_schema as schema

from conftest import blueprint

SERVICE = {
    "blueprint": {
        "schema": 1,
        "version": "0.1.0",
        "requires_reploy": ">=0.8.0.dev1",
        "compatibility": {"platforms": ["linux/amd64", "linux/arm64"]},
    },
    "environment": {
        "id": "service",
        "control_script": "servicectl",
        "vars": {"port": 8080, "verify": False, "open": True, "names": ["a", "b"]},
        "base": {"image": "debian:13", "exports": {"sh": {"executable": "/bin/sh"}}},
        "packages": {"os": ["ca-certificates", {"package": "bash", "exports": {"bash": {"executable": "/usr/bin/bash"}}}]},
        "applications": {
            "server": {
                "packages": {
                    "os": [{"package": "python3", "exports": {"python": {"executable": "/usr/bin/python3"}}}, "curl"],
                    "python": {
                        "interpreter": {"command": "python", "version": ">=3.11", "supplier": "os"},
                        "requirements": ["example-server"],
                    },
                    "tools": ["tool:bash==5.2.37~1"],
                },
                "options": {"extra": {"description": "More.", "packages": {"python": {"requirements": ["example-extra"]}}}},
                "executables": {
                    "serve": {
                        "source": "python",
                        "binary": "example-server",
                        "order": ["binary", "prefix", "command", "forwarded", "suffix"],
                        "argv_prefix": ["--quiet"],
                        "argv_suffix": ["--"],
                    }
                },
            }
        },
        "allow_concurrent": "no",
        "runtime": {"network": {"public": "allow", "local": "deny", "ambiguous": "require-both"}},
        "settings": {"run_history": {"limit": 5, "max_age": "1d12h"}},
        "terminal": {"color_env": "EXAMPLE_COLOR"},
        "install": {
            "target": {"default_path": "{{ reploy.install_root }}/{{ environment.id }}"},
            "system": {"account": {"user": "example", "group": "example", "on_missing": "create"}},
            "after_install": [{"actions": [{"environment": ["check"]}]}],
            "success": {"lines": ["installed in {{ reploy.scope }} scope"]},
        },
        "mounts": {
            "data": {"target": "/data", "writable": "{{ open }}", "update_policy": "preserve"},
            "config": {"target": "/conf", "update_policy": "preserve"},
        },
        "commands": {
            "serve": {"executable": "server.serve", "argv": ["serve"]},
            "check": {
                "executable": "server.serve",
                "trigger": ["check"],
                "native_command": True,
                "deployed_command": "{{ open }}",
                "forward_flags": ["--live"],
                "argv": ["check"],
                "order": ["binary", "command", "forwarded"],
                "mounts": {"data": {"writable": False}},
            },
        },
        "workload": {
            "command": "serve",
            "endpoints": {
                "http": {
                    "scheme": "http",
                    "port": "{{ port }}",
                    "readiness": {"path": "/", "timeout": "30s", "interval": "1s", "tls_verify": "{{ verify }}"},
                }
            },
            "runtime": {
                "before_start": [{"actions": [{"environment": ["check"]}]}],
                "after_start": [{"requires": {"endpoints": ["http"]}, "actions": [{"environment": ["check", "--live"]}]}],
                "before_stop": [{"actions": [{"environment": ["check"]}]}],
                "after_stop": [{"actions": [{"environment": ["check"]}]}],
            },
        },
    },
    "docker": {
        "mounts": {
            "data": {"extends": "environment.mounts.data", "mode": "volume", "name": "data"},
            "config": {"extends": "environment.mounts.config", "mode": "managed-bind", "source": "conf"},
        },
        "workload": {
            "restart": "unless-stopped",
            "endpoints": {
                "http": {
                    "extends": "environment.workload.endpoints.http",
                    "bind": {"address": "0.0.0.0"},
                    "publish": {"address": "127.0.0.1", "staging": 18080, "deployed": "{{ port }}"},
                }
            },
        },
    },
}
INTERVAL = {"container_start": 0, "host_start": "{{ host }}", "count": 16}
MAPPED = blueprint(
    vars={"host": 100000},
    install={"target": {"default_paths": {"linux": "/opt/example"}}},
    runtime={"user": "example", "identity_mapping": {"schema": 1, "profile": "bounded", "uids": [INTERVAL], "gids": [INTERVAL]}},
)
POLICY = blueprint(
    packages={"os": ["bash"]},
    applications={
        "shell": {
            "packages": {
                "os": [{"package": "dash", "exports": {"dash": {"executable": "/usr/bin/dash"}}}],
                "tools": [
                    {
                        "tool": "bash",
                        "version": "==5.2.37~1",
                        "definition_revision": 1,
                        "binding": ["sh"],
                        "select": {"variant": "full", "parts": ["a", "b"]},
                    }
                ],
            },
            "executables": {"dash": {"source": "os", "binary": "dash", "role": "app"}},
        }
    },
    runtime={
        "identity_policy": {
            "schema": 1,
            "users": {
                "worker": {"uid": 200, "full_name": "A Worker", "primary_group": "worker", "supplementary_groups": ["extra"]},
                "other": 201,
            },
            "groups": {"worker": 200, "other": 201, "extra": 300},
            "roles": {"app": {"user": "worker", "capabilities": []}},
        }
    },
)


@pytest.mark.parametrize("document", [blueprint(), SERVICE, MAPPED, POLICY], ids=["smallest", "service", "mapping", "policy"])
def test_reploy_accepts_what_the_types_accept(document, emit, reploy):
    text = emit(document)
    assert OmegaConf.to_container(OmegaConf.create(text)) == document
    reploy(text)


MAPPING_FORMS = {"os": schema.APTPackageRequest, "tools": schema.ToolRequest, "users": schema.IdentityPolicyUser}


def used_fields(kind, value, used):
    """Collect (class, field) pairs that a document sets."""
    if typing.get_origin(kind) is typing.Union:
        for option in typing.get_args(kind):
            used_fields(option, value, used)
    elif typing.get_origin(kind) is list and isinstance(value, list):
        for item in value:
            used_fields(typing.get_args(kind)[0], item, used)
    elif typing.get_origin(kind) is dict and isinstance(value, dict):
        for item in value.values():
            used_fields(typing.get_args(kind)[1], item, used)
    elif dataclasses.is_dataclass(kind) and isinstance(value, dict):
        for name, item in value.items():
            used.add((kind.__name__, name))
            used_fields(typing.get_type_hints(kind)[name], item, used)
            if name in MAPPING_FORMS:  # the type is Any, and the mapping form has a class
                for entry in item.values() if isinstance(item, dict) else item:
                    used_fields(MAPPING_FORMS[name], entry, used)


def test_every_field_is_checked_with_reploy():
    """A field that Reploy drops or renames must fail the test above."""
    used = set()
    for document in (SERVICE, MAPPED, POLICY):
        used_fields(schema.Blueprint, document, used)
    everything = {
        (kind.__name__, item.name)
        for kind in vars(schema).values()
        if dataclasses.is_dataclass(kind)
        for item in dataclasses.fields(kind)
    }
    assert everything - used == set()
