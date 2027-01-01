"""Selected files are copied exactly, and only if they match their manifest."""

import hashlib
import json
import os
from pathlib import PurePosixPath

import pytest

from reploy_agent_sandbox.capture import capture_manifest, instructions, write_files
from reploy_agent_sandbox.errors import Invalid


@pytest.fixture
def source(tmp_path):
    root = tmp_path / "source"
    (root / "bin").mkdir(parents=True)
    (root / "a.txt").write_bytes(b"a\r\n\0")
    (root / "bin" / "run").write_bytes(b"#!/bin/sh\n")
    (root / "bin" / "run").chmod(0o755)
    (root / "unlisted").write_text("secret")
    return root


def entry(root, path, **changes):
    content = (root / path).read_bytes()
    return {"path": path, "sha256": hashlib.sha256(content).hexdigest(), "executable": os.access(root / path, os.X_OK), **changes}


def capture(root, entries, **changes):
    manifest = root.parent / "manifest.json"
    manifest.write_text(json.dumps({"schema_version": 1, "files": entries, **changes}))
    return capture_manifest((root, PurePosixPath()), (manifest.parent, PurePosixPath(manifest.name)), "test")


def test_exactly_the_listed_files_are_copied(source, tmp_path):
    files = capture(source, [entry(source, "a.txt"), entry(source, "bin/run")])
    write_files(tmp_path / "copy", files)
    copied = {str(path.relative_to(tmp_path / "copy")) for path in (tmp_path / "copy").rglob("*") if path.is_file()}
    assert copied == {"a.txt", "bin/run"}
    assert (tmp_path / "copy" / "a.txt").read_bytes() == b"a\r\n\0"
    assert (tmp_path / "copy" / "a.txt").stat().st_mode & 0o777 == 0o600
    assert (tmp_path / "copy" / "bin" / "run").stat().st_mode & 0o777 == 0o700


@pytest.mark.parametrize(
    "path",
    ["../source/a.txt", "/etc/passwd", "./a.txt", "bin//run", "bin/", "", "a\\b", "a\nb", "bin/../a.txt", ".reploy-agent-sandbox/x", 5, None],
)
def test_unsafe_paths_are_refused(source, path):
    with pytest.raises(Invalid):
        capture(source, [{"path": path, "sha256": "0" * 64, "executable": False}])


def test_changed_content_mode_or_hash_is_refused(source):
    good = entry(source, "a.txt")
    for changes in ({"sha256": "0" * 64}, {"executable": True}, {"sha256": good["sha256"].upper()}):
        with pytest.raises(Invalid, match="does not match"):
            capture(source, [{**good, **changes}])


def test_links_and_special_files_are_refused(source, tmp_path):
    (source / "link").symlink_to("a.txt")
    (source / "linked").symlink_to("bin")
    os.mkfifo(source / "pipe")
    fake = {"sha256": "0" * 64, "executable": False}
    for path in ("link", "linked/run", "pipe", "bin", "missing", "a.txt/b"):
        with pytest.raises(Invalid):
            capture(source, [{"path": path, **fake}])


def test_malformed_manifests_are_refused(source, tmp_path):
    good = entry(source, "a.txt")
    for entries, changes in (
        ([], {}),
        ([good, good], {}),
        ([{**good, "path": "bin"}, entry(source, "bin/run")], {}),
        ([{**good, "extra": 1}], {}),
        ([{**good, "executable": 1}], {}),
        (["a.txt"], {}),
        ([good], {"schema_version": 2}),
        ([good], {"more": 1}),
        ({"a.txt": good}, {}),
    ):
        with pytest.raises(Invalid):
            capture(source, entries, **changes)
    for text in ("", "[]", '{"schema_version": 1, "schema_version": 1, "files": []}', "[" * 100_000):
        (tmp_path / "manifest.json").write_text(text)
        with pytest.raises(Invalid):
            capture_manifest((source, PurePosixPath()), (tmp_path, PurePosixPath("manifest.json")), "test")


def test_instruction_files_are_named(source):
    (source / ".claude").mkdir()
    for path in ("AGENTS.md", ".claude/settings.json"):
        (source / path).write_text("x")
    files = capture(source, [entry(source, path) for path in ("a.txt", "AGENTS.md", ".claude/settings.json")])
    assert instructions(files) == ["AGENTS.md", ".claude/settings.json"]
