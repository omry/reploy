#!/usr/bin/env python3
"""Run a command with a real Docker engine on a GitHub Windows ARM64 runner.

These runners have no nested virtualization, so WSL 2 and Docker Desktop cannot
start. QEMU can still emulate a small ARM64 Linux machine in software. The engine
runs there, and Windows programs reach it through the usual named pipe. As with
Docker Desktop, containers can mount Windows folders. Only the command's
temporary directory is shared.

This changes the machine: it adds an administrator for the shared folder. Use it
only on a disposable runner.
"""

import argparse
import contextlib
import functools
import hashlib
import http.server
import json
import multiprocessing.connection
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import socket
import subprocess
import sys
import threading
import time
import zipfile

DOWNLOADS = {
    "linux.qcow2": (
        "https://dl-cdn.alpinelinux.org/alpine/v3.25/releases/cloud/alpine-3.25.1-aarch64-cloudinit-r0.qcow2",
        "14f19b593d903232e40f874d28fe63b4f32b726f1ac9ac92887b97c94b00e612",
    ),
    "docker.zip": (
        "https://download.docker.com/win/static/stable/aarch64/docker-29.10.2.zip",
        "bf703309fa2aa543a3daef7f48803cdae20499567fed6008891fad8e5bad565b",
    ),
    "docker-buildx.exe": (
        "https://github.com/docker/buildx/releases/download/v0.39.1/buildx-v0.39.1.windows-arm64.exe",
        "2edf4093a6eefc56c140a00b781c332e0654591e5952d7f13a8dd8353a9a57e1",
    ),
}
MSYS2 = Path(r"C:\msys64")
PIPE = r"\\.\pipe\docker_engine"
SHARE, MOUNT = "reploy-engine", "/mnt/windows"
START_LIMIT = 600
# The runner is address 10.0.2.2 for the Linux machine.
# As with Docker Desktop, any container user may change files below the mount.
LINUX_SETUP = """exec >/dev/ttyAMA0 2>&1
set -eux
apk add --no-progress docker-engine docker-openrc cifs-utils
mkdir -p /etc/docker {mount}
echo '{{"hosts":["unix:///var/run/docker.sock","tcp://0.0.0.0:2375"]}}' > /etc/docker/daemon.json
mount -t cifs //10.0.2.2/{share} {mount} -o credentials=/root/share,file_mode=0777,dir_mode=0777,mfsymlinks,noperm,nobrl
rc-service cgroups start
rc-service docker start
"""


def run(*command):
    """Run a setup command and show its output only if it fails."""
    done = subprocess.run(command, capture_output=True, text=True, errors="replace", stdin=subprocess.DEVNULL)
    if done.returncode:
        raise SystemExit(f"{command[0]} failed ({done.returncode}):\n{done.stdout[-3000:]}\n{done.stderr[-3000:]}")


def install(root):
    for name, (url, digest) in DOWNLOADS.items():
        target = root / name
        run("curl.exe", "--fail", "--location", "--silent", "--show-error", "--retry", "3", "--output", str(target), url)
        with target.open("rb") as source:
            if hashlib.file_digest(source, "sha256").hexdigest() != digest:
                raise SystemExit(f"{name}: SHA256 mismatch")
    with zipfile.ZipFile(root / "docker.zip") as archive:
        archive.extract("docker/docker.exe", root)
    plugins = Path.home() / ".docker" / "cli-plugins"
    plugins.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(root / "docker-buildx.exe", plugins / "docker-buildx.exe")
    # ncurses is missing from the dependencies of the qemu package.
    packages = [f"mingw-w64-clang-aarch64-{name}" for name in ("qemu", "ncurses")]
    run(str(MSYS2 / "usr/bin/pacman.exe"), "-Sy", "--noconfirm", "--needed", *packages)


def share(folder):
    """Share a folder with the Linux machine and return the credentials file."""
    user, password = "reploy-engine", "Aa1!" + secrets.token_hex(5)
    run("net", "user", user, password, "/add")
    # Private folders admit only their owner and administrators. Without this
    # setting, an administrator has no such rights over the network.
    run("net", "localgroup", "Administrators", user, "/add")
    policy = r"HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System"
    run("reg", "add", policy, "/v", "LocalAccountTokenFilterPolicy", "/t", "REG_DWORD", "/d", "1", "/f")
    run("net", "share", f"{SHARE}={folder}", f"/grant:{user},FULL")
    return f"username={user}\npassword={password}\n"


def serve_setup(root, credentials):
    """Give the Linux machine its first-boot setup. Return the port."""
    folder = root / "setup"
    folder.mkdir()
    files = {
        "meta-data": "instance-id: reploy\nlocal-hostname: engine\n",
        "network-config": "",
        "vendor-data": "",
        "share": credentials,
        "setup": LINUX_SETUP.format(mount=MOUNT, share=SHARE),
    }
    handler = type("Quiet", (http.server.SimpleHTTPRequestHandler,), {"log_message": lambda *_: None})
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(handler, directory=str(folder)))
    source = f"http://10.0.2.2:{server.server_port}"
    files["user-data"] = f"#cloud-config\nruncmd:\n  - wget -qO /root/share {source}/share\n  - wget -qO /root/setup {source}/setup\n  - sh /root/setup\n"
    for name, content in files.items():
        (folder / name).write_text(content, newline="\n")
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return source


def start_linux(root, source, port):
    tools = MSYS2 / "clangarm64"
    environment = dict(os.environ, PATH=f"{tools / 'bin'};{os.environ['PATH']}")
    disk, firmware = root / "linux.qcow2", root / "firmware.fd"
    subprocess.run([str(tools / "bin/qemu-img.exe"), "resize", "-q", str(disk), "20G"], env=environment, check=True)
    # The machine needs firmware of exactly 64 MiB.
    firmware.write_bytes((tools / "share/qemu/edk2-aarch64-code.fd").read_bytes().ljust(64 * 2**20, b"\0"))
    return subprocess.Popen([
        str(tools / "bin/qemu-system-aarch64.exe"), "-machine", "virt,gic-version=3", "-cpu", "neoverse-n1",
        "-accel", "tcg,thread=multi,tb-size=1024", "-smp", "4", "-m", "6144", "-display", "none", "-monitor", "none",
        "-drive", f"if=pflash,format=raw,readonly=on,file={firmware}", "-drive", f"if=virtio,file={disk},cache=unsafe",
        "-netdev", f"user,id=net,hostfwd=tcp:127.0.0.1:{port}-:2375", "-device", "virtio-net-pci,netdev=net",
        "-device", "virtio-rng-pci", "-smbios", f"type=1,serial=ds=nocloud;s={source}/",
        "-serial", f"file:{root / 'console.log'}",
    ], env=environment)


def wait_for_engine(machine, port):
    end = time.monotonic() + START_LIMIT
    while time.monotonic() < end:
        if machine.poll() is not None:
            raise SystemExit(f"the Linux machine ended: {machine.returncode}")
        with contextlib.suppress(OSError):
            with socket.create_connection(("127.0.0.1", port), timeout=5) as probe:
                probe.sendall(b"GET /_ping HTTP/1.0\r\n\r\n")
                if b"200 OK" in probe.recv(4096):
                    return
        time.sleep(1)
    raise SystemExit("the Docker engine did not start in time")


def translate(request, folder):
    """Replace Windows paths in a container request with the Linux ones."""
    head, _, body = request.partition(b"\r\n\r\n")
    config = json.loads(body)
    for mount in config.get("HostConfig", {}).get("Mounts") or []:
        source = mount.get("Source", "").replace("\\", "/")
        root = folder.as_posix()
        if mount.get("Type") == "bind" and source.lower().startswith(root.lower() + "/"):
            mount["Source"] = MOUNT + source[len(root):]
    body = json.dumps(config).encode()
    return re.sub(rb"(?i)(\r\ncontent-length:) *\d+", rb"\1 %d" % len(body), head) + b"\r\n\r\n" + body


def serve(client, port, folder):
    """Copy one connection. Either side can end at any time, also in the middle of a call."""
    try:
        engine = socket.create_connection(("127.0.0.1", port))
    except OSError:
        client.close()
        raise
    threading.Thread(target=to_client, args=(engine, client), daemon=True).start()
    try:
        with contextlib.suppress(OSError, EOFError):
            while True:
                data = client.recv_bytes()
                if not data:  # an empty message ends the input, not the connection
                    engine.shutdown(socket.SHUT_WR)
                    continue
                if re.match(rb"POST \S*/containers/create[? ]", data):
                    size = int(re.search(rb"(?i)\r\ncontent-length: *(\d+)", data)[1])
                    while len(data.partition(b"\r\n\r\n")[2]) < size:
                        data += client.recv_bytes()
                    data = translate(data, folder)
                engine.sendall(data)
    finally:
        with contextlib.suppress(OSError):
            engine.shutdown(socket.SHUT_RDWR)  # to_client then ends the client


def to_client(engine, client):
    with contextlib.suppress(OSError):
        while data := engine.recv(65536):
            client.send_bytes(data)
    with contextlib.suppress(OSError):
        client.close()
    engine.close()


def relay(port, folder):
    server = multiprocessing.connection.Listener(PIPE, "AF_PIPE")

    def accept():
        while True:
            try:
                client = server.accept()
            except OSError:
                continue  # this client left before it was served
            threading.Thread(target=serve, args=(client, port, folder), daemon=True).start()

    threading.Thread(target=accept, daemon=True).start()


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("command", nargs=argparse.REMAINDER, help="command to run with the engine")
    args = parser.parse_args()
    if not args.command:
        parser.error("a command is required")
    if os.environ.get("GITHUB_ACTIONS") != "true" or os.name != "nt" or platform.machine() != "ARM64":
        parser.error("requires a disposable GitHub Windows ARM64 runner")
    root = Path(os.environ["RUNNER_TEMP"]).resolve() / "reploy-engine"
    folder = root / "shared"
    folder.mkdir(parents=True)
    started = time.monotonic()
    install(root)
    print(f"installed after {time.monotonic() - started:.0f}s", flush=True)
    with socket.create_server(("127.0.0.1", 0)) as reserved:
        port = reserved.getsockname()[1]
    machine = start_linux(root, serve_setup(root, share(folder)), port)
    result = 1
    try:
        wait_for_engine(machine, port)
        print(f"engine ready after {time.monotonic() - started:.0f}s", flush=True)
        relay(port, folder)
        environment = dict(os.environ, PATH=f"{root / 'docker'};{os.environ['PATH']}", TEMP=str(folder), TMP=str(folder))
        environment.pop("TMPDIR", None)
        result = subprocess.run([shutil.which(args.command[0]) or args.command[0], *args.command[1:]], env=environment).returncode
    finally:
        machine.kill()
        machine.wait()
        console = root / "console.log"
        if result and console.exists():
            print(f"Linux console:\n{console.read_text(errors='replace')[-6000:]}", flush=True)
    sys.exit(result)


if __name__ == "__main__":
    main()
