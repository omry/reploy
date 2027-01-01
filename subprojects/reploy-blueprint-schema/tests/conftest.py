import os
import subprocess

from omegaconf import OmegaConf
import pytest

from reploy_blueprint_schema import Blueprint


@pytest.fixture
def reploy(tmp_path):
    """Check YAML text with the real `reploy validate` and return its message."""
    binary = os.environ.get("REPLOY_BINARY")
    if not binary:
        pytest.fail("set REPLOY_BINARY to the reploy command under test")

    def validate(text, accepted=True):
        file = tmp_path / "test.blueprint.yaml"
        file.write_text(text, encoding="utf-8")
        done = subprocess.run([binary, "validate", str(file)], capture_output=True, text=True, timeout=60)
        message = done.stdout + done.stderr
        assert (done.returncode == 0) == accepted, f"{message}\n{text}"
        return message

    return validate


@pytest.fixture
def emit():
    """Check authored data against the types, then write the authored data."""

    def check_and_write(data):
        authored = OmegaConf.create(data)
        OmegaConf.merge(OmegaConf.structured(Blueprint), OmegaConf.to_container(authored, resolve=True))
        return OmegaConf.to_yaml(authored, resolve=True)

    return check_and_write


def blueprint(**environment):
    """The smallest valid blueprint, with more environment fields."""
    return {
        "blueprint": {"schema": 1, "version": "0.1.0", "compatibility": {"platforms": ["linux/amd64"]}},
        "environment": {"id": "test", "base": {"image": "debian:13"}, **environment},
    }
