import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest

EXAMPLE = Path(__file__).resolve().parents[1] / "examples" / "coding-task"


@pytest.fixture
def reploy():
    binary = os.environ.get("REPLOY_BINARY")
    if not binary:
        pytest.fail("set REPLOY_BINARY to the reploy command under test")
    return binary


@pytest.fixture
def project(tmp_path):
    """A private copy of the example that a test can change."""
    return Path(shutil.copytree(EXAMPLE, tmp_path / "project"))


@pytest.fixture
def generate(project, tmp_path, reploy):
    """Run the real command on the copy and return its exit code, result and output directory."""

    def run(*arguments, code=0, out=tmp_path / "out", **options):
        command = [sys.executable, "-m", "reploy_agent_sandbox", "generate", "--json", "--reploy", reploy]
        command += ["--config", str(project / "conf" / "sandbox.yaml"), "--out", str(out), *arguments]
        done = subprocess.run(command, capture_output=True, text=True, timeout=120, **options)
        assert done.returncode == code, done.stdout + done.stderr
        result = json.loads(done.stdout)
        assert result["outcome"] == {0: "ok", 2: "invalid"}[code]
        if code:
            assert not Path(out).exists()
            return result["error"]["message"]
        return Path(result["directory"])

    return run


def append(path, text):
    path.write_text(path.read_text() + text)


def replace(path, old, new):
    text = path.read_text()
    assert text.count(old) == 1, (old, text)
    path.write_text(text.replace(old, new))
