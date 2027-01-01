"""Read selected local files without following links, and keep exact copies."""

from contextlib import contextmanager
from dataclasses import dataclass, replace
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import stat
import unicodedata

from .errors import Invalid

STATE_DIRECTORY = ".reploy-agent-sandbox"
MAX_MANIFEST_BYTES = 16 * 2**20
MAX_SOURCE_FILES = 20_000
MAX_SOURCE_BYTES = 512 * 2**20
# Agent programs read these names as instructions or settings.
INSTRUCTION_NAMES = frozenset(
    {"AGENTS.md", "AGENTS.override.md", "CLAUDE.md", "CLAUDE.local.md", "GEMINI.md", ".mcp.json", ".agents", ".claude", ".codex", ".gemini"}
)


@dataclass(frozen=True)
class CapturedFile:
    path: str
    content: bytes
    executable: bool

    def identity(self):
        return {"path": self.path, "sha256": hashlib.sha256(self.content).hexdigest(), "executable": self.executable}


def unsafe_text(text):
    """Find control characters other than tab and newline, and broken Unicode."""
    return any(unicodedata.category(character) in ("Cc", "Cs") and character not in "\t\n" for character in text)


def relative_path(text, what):
    """Accept only a plain relative path that cannot leave its directory."""
    if not isinstance(text, str) or not text or "\\" in text or "\t" in text or "\n" in text or unsafe_text(text):
        raise Invalid(f"{what}: {text!r} is not a plain relative path")
    if any(part in ("", ".", "..") for part in text.split("/")):
        raise Invalid(f"{what}: {text!r} must be relative, without empty, '.' or '..' parts")
    return PurePosixPath(text)


@contextmanager
def _open_below(root, path):
    """Open a file below root. Neither root nor a part of path may be a link."""
    directory = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        for part in path.parts[:-1]:
            below = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=directory)
            os.close(directory)
            directory = below
        file = os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC, dir_fd=directory)
    finally:
        os.close(directory)
    with os.fdopen(file, "rb") as stream:
        yield stream


def read_file(root, path, limit, what):
    """Read one regular file that does not change while it is read."""
    try:
        with _open_below(root, path) as stream:
            before = os.fstat(stream.fileno())
            if not stat.S_ISREG(before.st_mode):
                raise Invalid(f"{what}: {path} is not a regular file")
            content = stream.read(limit + 1)
            after = os.fstat(stream.fileno())
    except OSError as error:
        raise Invalid(f"{what}: cannot read {Path(root) / path} without following links: {error.strerror}") from error
    if len(content) > limit:
        raise Invalid(f"{what}: {path} is larger than {limit} bytes")
    if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (after.st_size, after.st_mtime_ns, after.st_ctime_ns):
        raise Invalid(f"{what}: {path} changed while it was read")
    return CapturedFile(str(path), content, bool(before.st_mode & 0o111))


def _unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("a name is used twice in one object")
    return result


def _manifest_entries(file, what):
    try:
        manifest = json.loads(file.content, object_pairs_hook=_unique_object)
    except (ValueError, RecursionError) as error:
        raise Invalid(f"{what}: {file.path} is not valid JSON: {error}") from error
    if not isinstance(manifest, dict) or set(manifest) != {"schema_version", "files"} or manifest["schema_version"] != 1:
        raise Invalid(f"{what}: a manifest has exactly schema_version 1 and files")
    entries = manifest["files"]
    if not isinstance(entries, list) or not 0 < len(entries) <= MAX_SOURCE_FILES:
        raise Invalid(f"{what}: a manifest lists 1 to {MAX_SOURCE_FILES} files")
    paths = set()
    for entry in entries:
        if not isinstance(entry, dict) or set(entry) != {"path", "sha256", "executable"}:
            raise Invalid(f"{what}: every file has exactly path, sha256 and executable")
        if not isinstance(entry["sha256"], str) or not isinstance(entry["executable"], bool):
            raise Invalid(f"{what}: {entry['path']!r} needs a sha256 text and a boolean executable")
        path = relative_path(entry["path"], what)
        if path in paths:
            raise Invalid(f"{what}: {path} is listed twice")
        if STATE_DIRECTORY in path.parts:
            raise Invalid(f"{what}: {path} is output of this tool and cannot be an input")
        paths.add(path)
    for path in paths:
        if not paths.isdisjoint(path.parents):
            raise Invalid(f"{what}: {path} is below another listed file")
    return entries


def capture_manifest(source, manifest, what):
    """Return exactly the files that a manifest lists, after checking each one.

    source and manifest are (directory, relative path) pairs. Only links above that
    directory are followed.
    """
    (source_root, source_path), (manifest_root, manifest_path) = source, manifest
    listed = read_file(manifest_root, manifest_path, MAX_MANIFEST_BYTES, f"{what} manifest")
    files, remaining = [], MAX_SOURCE_BYTES
    for entry in _manifest_entries(listed, f"{what} manifest"):
        file = replace(read_file(source_root, source_path / entry["path"], remaining, what), path=entry["path"])
        remaining -= len(file.content)
        if file.identity() != entry:
            raise Invalid(f"{what}: {entry['path']} does not match its manifest entry; found {json.dumps(file.identity())}")
        files.append(file)
    return files


def instructions(files):
    """Name the captured files that an agent program can read as instructions."""
    return [file.path for file in files if not INSTRUCTION_NAMES.isdisjoint(PurePosixPath(file.path).parts)]


def write_files(directory, files):
    """Write captured files below a new private directory."""
    directory.mkdir(mode=0o700, parents=True)
    for file in files:
        target = directory / file.path
        target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        with open(os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o700 if file.executable else 0o600), "wb") as stream:
            stream.write(file.content)
