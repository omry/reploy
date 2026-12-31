#!/usr/bin/env python3
"""App run recovery through the real CLI and a real local Docker engine.

It loses clients on purpose, then checks what `reploy runs` reports against the
engine itself. It uses no credentials and removes only what it created.
"""

import argparse
import contextlib
import json
import multiprocessing.connection
import os
from pathlib import Path
import re
import shlex
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import uuid

HOLD = "trap 'exit 43' TERM; echo READY; while :; do sleep 1 & wait $!; done"
WAIT = 60
WINDOWS = os.name == "nt"


def fail(message):
    raise AssertionError(message)


def until(check, what, limit=WAIT):
    end = time.monotonic() + limit
    while time.monotonic() < end:
        value = check()
        if value:
            return value
        time.sleep(.2)
    fail(f"timed out: {what}")


def expect(facts, what, **wanted):
    observed = {name: facts.get(name) for name in wanted}
    if observed != wanted:
        fail(f"{what}: {observed}, expected {wanted}")


def docker(*arguments):
    return subprocess.run(["docker", *arguments], check=True, capture_output=True, text=True, encoding="utf-8", timeout=WAIT).stdout.split()


class Stream:
    """One engine connection: a Unix socket, or a named pipe on Windows."""

    def __init__(self, raw):
        self.raw = raw

    @classmethod
    def connect(cls, address):
        if WINDOWS:
            return cls(multiprocessing.connection.Client(address, "AF_PIPE"))
        raw = socket.socket(socket.AF_UNIX)
        raw.connect(address)
        return cls(raw)

    def receive(self):
        """Return the next bytes, or None at the end."""
        if not WINDOWS:
            return self.raw.recv(65536) or None
        try:
            return self.raw.recv_bytes()  # an empty message is a half-close
        except EOFError:
            return None

    def send(self, data):
        self.raw.send_bytes(data) if WINDOWS else self.raw.sendall(data)

    def finish(self):
        self.raw.close() if WINDOWS else self.raw.shutdown(socket.SHUT_WR)

    def drop(self):
        with contextlib.suppress(OSError):
            self.raw.close() if WINDOWS else self.raw.shutdown(socket.SHUT_RDWR)


class Relay:
    """A second address for the engine that can stall, go away and come back.

    It can also withhold `docker create`, so that a client is lost before the
    engine sees the request.
    """

    def __init__(self, host, workspace):
        if WINDOWS:
            self.engine = host.removeprefix("npipe://").replace("/", "\\")
            self.path = rf"\\.\pipe\{workspace.name}"
            self.host = f"npipe:////./pipe/{workspace.name}"
        else:
            self.engine, self.path = host.removeprefix("unix://"), str(workspace / "engine.sock")
            self.host = f"unix://{self.path}"
        self.server, self.stalled, self.withhold, self.withheld = None, False, False, None

    def open(self):
        self.streams = []
        if WINDOWS:
            self.server = multiprocessing.connection.Listener(self.path, "AF_PIPE")
        else:
            self.server = socket.socket(socket.AF_UNIX)
            self.server.bind(self.path)
            self.server.listen(64)
        self.accepting = threading.Thread(target=self.accept, args=(self.server,), daemon=True)
        self.accepting.start()

    def accept(self, server):
        while True:
            try:
                raw = server.accept()
            except OSError:
                return
            if self.server is not server:
                return  # closed; see close()
            client = Stream(raw if WINDOWS else raw[0])
            self.streams.append(client)
            if not self.stalled:  # otherwise connected, but never answered
                threading.Thread(target=self.serve, args=(client,), daemon=True).start()

    def serve(self, client):
        try:
            upstream = Stream.connect(self.engine)
        except OSError:
            client.drop()
            raise
        self.streams.append(upstream)
        threading.Thread(target=self.copy, args=(upstream, client), daemon=True).start()
        self.copy(client, upstream, requests=True)

    def copy(self, source, target, requests=False):
        # Either side can end at any time, also in the middle of a call.
        with contextlib.suppress(Exception):
            while (data := source.receive()) is not None:
                if requests and self.withhold and b"/containers/create" in data.partition(b"\r\n")[0]:
                    size = int(re.search(rb"(?i)\r\ncontent-length: *(\d+)", data)[1])
                    while len(data.partition(b"\r\n\r\n")[2]) < size:
                        data += source.receive()
                    self.withheld = data
                    return
                target.send(data)
        with contextlib.suppress(Exception):
            target.finish()

    def create(self, request):
        """Send a withheld request to the engine and return the container ID."""
        upstream, answer = Stream.connect(self.engine), b""
        timer = threading.Timer(WAIT, upstream.drop)
        timer.start()
        try:
            upstream.send(request)
            while not (created := re.search(rb'"Id":"([0-9a-f]{64})"', answer)):
                data = upstream.receive()
                if data is None:
                    fail(f"the engine refused a late create: {answer}")
                answer += data
            return created[1].decode()
        finally:
            timer.cancel()
            upstream.drop()

    def drop(self):
        for stream in self.streams:
            stream.drop()

    def close(self):
        server, self.server = self.server, None
        if WINDOWS:
            Stream.connect(self.path).drop()  # wakes the waiting accept
            self.accepting.join(timeout=WAIT)
        else:
            os.unlink(self.path)
        server.close()
        self.drop()


class Deployment:
    def __init__(self, reploy, workspace, name, concurrent="yes"):
        self.root = workspace / name
        self.stage, self.blueprint, self.concurrent = self.root / "stage", self.root / "fixture.blueprint.yaml", concurrent
        self.reploy, self.name, self.attempt = reploy, f"{name}-{uuid.uuid4().hex[:8]}", 0
        self.root.mkdir()
        self.env = dict(os.environ, NO_COLOR="1")
        self.write(100)
        self.cli("stage", str(self.blueprint))
        self.cli("build")

    def write(self, limit):
        self.blueprint.write_text(f"""blueprint:
  schema: 1
  version: 0.1.0
  compatibility:
    platforms: [linux/amd64, linux/arm64]
environment:
  id: {self.name}
  settings:
    run_history:
      limit: {limit}
  base:
    image: debian:13-slim
  allow_concurrent: {self.concurrent}
  applications:
    shell:
      packages:
        os:
          - package: bash
            exports:
              shell:
                executable: /usr/bin/bash
      executables:
        shell:
          source: os
          binary: shell
  commands:
    run:
      executable: shell.shell
      trigger: [run]
      native_command: true
      argv: [-c]
docker: {{}}
""")

    def cli(self, *arguments, code=0):
        command = [self.reploy, *arguments, "--dir", str(self.stage)]
        result = subprocess.run(command, env=self.env, capture_output=True, text=True, encoding="utf-8", timeout=600)
        if result.returncode != code:
            fail(f"{shlex.join(arguments)} exited {result.returncode}, expected {code}:\n{result.stdout}\n{result.stderr}")
        return result

    def remove(self):
        """Force removal. A slow engine can need more tries.

        Each try gives a lost run two seconds to settle. Reploy refuses to
        remove the deployment until that is confirmed.
        """
        for remaining in reversed(range(5)):
            try:
                return self.cli("stage", "--remove", "--force")
            except AssertionError as error:
                if not remaining or "is not settled" not in str(error):
                    raise
            print("retry removal: a lost run is not settled yet", flush=True)
            time.sleep(2)

    def runs(self, *arguments, code=0):
        return json.loads(self.cli("runs", *arguments, "--format", "json", code=code).stdout)

    def app(self, script, *options, code=0):
        """Run one app to its end and return its run ID."""
        self.attempt += 1
        receipt = self.root / f"attempt-{self.attempt}.runid"
        command = [self.reploy, "app", "--dir", str(self.stage), "--run-id-file", str(receipt), *options, "run", "--", script]
        result = subprocess.run(command, env=self.env, capture_output=True, text=True, encoding="utf-8", timeout=120)
        if result.returncode != code:
            fail(f"app exited {result.returncode}, expected {code}:\n{result.stdout}\n{result.stderr}")
        return receipt.read_text().strip()

    @contextlib.contextmanager
    def client(self, script, *options, ready=True):
        """Start an app client and give its process and run ID."""
        self.attempt += 1
        receipt, log = self.root / f"attempt-{self.attempt}.runid", self.root / f"attempt-{self.attempt}.log"
        command = [self.reploy, "app", "--dir", str(self.stage), "--run-id-file", str(receipt), *options, "run", "--", script]
        with log.open("w") as stream:
            process = subprocess.Popen(command, env=self.env, stdin=subprocess.DEVNULL, stdout=stream, stderr=subprocess.STDOUT)
        try:
            def started():
                if process.poll() is not None:
                    fail(f"client ended early: {log.read_text(encoding="utf-8", errors="replace")}")
                return receipt.exists() and (not ready or "READY" in log.read_text(encoding="utf-8", errors="replace"))
            until(started, f"client start: {log}")
            yield process, receipt.read_text().strip()
        finally:
            if process.poll() is None:
                process.kill()
            process.wait(timeout=WAIT)

    def lose(self, script=HOLD, **options):
        """Kill a client without warning while its app runs."""
        with self.client(script, **options) as (process, run_id):
            process.kill()
            process.wait(timeout=WAIT)
        return run_id

    def files(self):
        state = self.stage / ".reploy"
        return {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.read_bytes()) for p in state.rglob("*") if p.is_file() and "provider-store" not in p.parts}


def containers(run_id, *filters):
    return docker("ps", "--quiet", "--no-trunc", "--filter", f"label=io.reploy.app.run={run_id}", *filters)


def results_and_receipts(one, _):
    ok, failed = one.app("echo READY"), one.app("exit 7", code=7)
    expect(one.runs("inspect", ok), "success", availability="settled", terminal_cause="exited", exit_code=0)
    expect(one.runs("inspect", failed), "failure", availability="settled", terminal_cause="exited", exit_code=7)
    receipt = one.root / f"attempt-{one.attempt}.runid"
    one.cli("app", "--run-id-file", str(receipt), "run", code=1)
    if receipt.read_text().strip() != failed:
        fail("a refused launch changed the receipt")
    receipt.unlink()  # a lost receipt leaves the run in the history
    if failed not in [run["run_id"] for run in one.runs("list", "--all")["runs"]]:
        fail("a run without its receipt is not listed")
    broken = one.app("echo READY", "--output-file", str(one.root / "missing.json"), code=1)
    expect(one.runs("inspect", broken), "missing output", availability="settled", exit_code=0)


def lost_client_and_stop(one, two):
    with two.client(HOLD) as (other, neighbor):
        lost = one.lose()
        before = one.files()
        expect(one.runs("inspect", lost), "lost client", availability="unresolved", process_state="running", exit_code=None)
        if {run["run_id"]: run["status"] for run in one.runs("list")["runs"]} != {lost: "orphaned"}:
            fail("the lost run is not the only one listed as orphaned")
        if one.files() != before:
            fail("reading a run changed the deployment")
        expect(two.runs("inspect", lost), "wrong deployment", found=False, availability="unavailable")
        if len(containers(lost)) != 1:
            fail("the lost app is not running")
        stop = one.runs("stop", lost)
        expect(stop, "stop", action="stopped", complete=True)
        expect(stop["result"], "stopped run", exit_code=43, terminal_cause="stopped", cleanup_state="verified-absent")
        if containers(lost, "--all") or len(containers(neighbor)) != 1:
            fail("stop did not act on exactly its own container")
        expect(one.runs("stop", lost), "repeated stop", action="none", complete=True)
        expect(two.runs("stop", neighbor), "stop with a client", action="stopped", complete=True)
        if other.wait(timeout=WAIT) == 0:
            fail("the client of a stopped app reported success")


def recovery_by_the_next_command(one, _two):
    lost = one.lose("echo READY; sleep 2; exit 5")
    until(lambda: one.runs("inspect", lost)["process_state"] == "exited", "the lost app ends")
    running = one.lose()
    fresh = one.app("echo READY")
    # Recovery has two seconds in each command, and may leave the rest to the next.
    for _ in range(5):
        if all(one.runs("inspect", run_id)["availability"] == "settled" for run_id in (lost, running)):
            break
        one.app("echo READY")
    expect(one.runs("inspect", lost), "ended alone", availability="settled", exit_code=5, terminal_cause=None)
    expect(one.runs("inspect", running), "ended by recovery", availability="settled", terminal_cause="stopped", started="yes")
    expect(one.runs("inspect", fresh), "fresh run", availability="settled", terminal_cause="exited", exit_code=0)
    if containers(lost, "--all") or containers(running, "--all"):
        fail("recovery left a container")


def queued_run(_, two):
    with two.client(HOLD) as (_, active), two.client(HOLD, "--wait", ready=False) as (waiter, queued):
        until(lambda: two.runs("inspect", queued)["phase"] == "waiting", "the second run waits")
        expect(two.runs("stop", queued), "stop of a waiting run", action="canceled", complete=True)
        if waiter.wait(timeout=WAIT) == 0:
            fail("the canceled client reported success")
        expect(two.runs("inspect", queued), "canceled run", availability="settled", started="no", exit_code=None)
        expect(two.runs("inspect", active), "active run", availability="active", process_state="running")


@contextlib.contextmanager
def through(relay, deployment):
    """Let a deployment reach the engine only through the relay."""
    direct = deployment.env
    deployment.env = dict(direct, DOCKER_HOST=relay.host, DOCKER_CONTEXT="")
    try:
        yield
    finally:
        deployment.env = direct


def unconfirmed_create(one, relay):
    """Withhold `docker create`, lose the client, and create it later or never."""

    def lose_during_create():
        relay.withhold, relay.withheld = True, None
        try:
            with one.client(HOLD, ready=False) as (process, run_id):
                until(lambda: relay.withheld, "the create request")
                started = time.monotonic()
                expect(one.runs("list", "--timeout", "1s", code=1), "busy deployment", error_codes=["request-timeout"])
                if time.monotonic() - started > 5:
                    fail("the time limit was not kept")
                process.kill()
                process.wait(timeout=WAIT)
            relay.drop()  # `docker create` can outlive the client
        finally:
            relay.withhold = False
        stop = one.runs("stop", run_id, code=1)
        expect(stop, "stop without a container", action="none", complete=False, error_codes=["uncertain-create"])
        return run_id, relay.withheld

    late, create = lose_during_create()
    relay.create(create)
    expect(one.runs("stop", late), "stop after a late create", action="stopped", complete=True)
    expect(one.runs("inspect", late), "late run", availability="settled", started="no")
    if containers(late, "--all"):
        fail("the late container remains")

    gone, create = lose_during_create()
    refused = one.cli("stage", "--remove", code=1)
    if gone not in refused.stderr or not one.stage.exists():
        fail(f"removal did not name the unsettled run: {refused.stderr}")
    one.cli("runs", "abandon", gone, code=2)
    expect(one.runs("abandon", gone, "--acknowledge-unverified"), "abandon", action="abandoned", management_released=True, cleanup_verified=False)
    appeared = relay.create(create)
    try:
        one.app("echo READY")
        expect(one.runs("stop", gone), "stop of an abandoned run", action="none", complete=False)
        expect(one.runs("inspect", gone), "abandoned run", availability="abandoned", cleanup_state="unknown")
        if containers(gone, "--all") != [appeared]:
            fail("Reploy touched the container of an abandoned run")
    finally:
        docker("rm", "--force", appeared)


def engine_away(two, relay):
    lost = two.lose()
    try:
        relay.stalled = True
        started = time.monotonic()
        stall = two.runs("inspect", lost, "--timeout", "3s")
        expect(stall, "engine that never answers", engine_reachable="no", process_state="unknown", container_state="unknown")
        if "engine-timeout" not in stall["reason_codes"] or time.monotonic() - started > 6:
            fail(f"the time limit was not kept: {stall['reason_codes']}, {time.monotonic() - started:.1f}s")
        relay.stalled = False
        relay.close()
        expect(two.runs("inspect", lost), "engine away", engine_reachable="no", process_state="unknown", container_state="unknown")
        stop = two.runs("stop", lost, "--timeout", "5s", code=1)
        expect(stop, "stop without an engine", action="none", complete=False, error_codes=["engine-unreachable"])
        if len(containers(lost)) != 1:
            fail("the app did not keep running")
        relay.open()
        expect(two.runs("stop", lost), "stop with the engine back", action="stopped", complete=True)
    finally:
        # The lost run is recorded on this address, so cleanup needs it too.
        relay.stalled = False
        if relay.server is None:
            relay.open()


def history_settings(one, _):
    def current():
        return json.loads((one.stage / ".reploy" / "state.json").read_text())["current"]

    # History times are whole seconds, and equal times are ordered by run ID. The
    # last run is the newest only if it ends in a later second.
    time.sleep(1)
    recent, before = one.app("echo READY"), current()
    one.write(1)
    one.cli("stage", str(one.blueprint), "--update")
    listed = one.runs("list", "--all")["runs"]
    if [run["run_id"] for run in listed] != [recent]:
        fail(f"the new limit did not keep only the newest run, {recent}: {listed}")
    one.cli("build")
    after = current()
    if after["reference"] == before["reference"] or after["image_digest"] != before["image_digest"]:
        fail(f"the settings were not published on the same image: {before}, {after}")
    time.sleep(1)
    newest = one.app("echo READY")
    listed = one.runs("list", "--all")["runs"]
    if [run["run_id"] for run in listed] != [newest]:
        fail(f"the new limit was not applied to the next run, {newest}: {listed}")


def removal(one, two):
    lost = [one.lose(), two.lose()]
    for deployment, run_id in zip((one, two), lost):
        deployment.remove()
        if deployment.stage.exists() or containers(run_id, "--all"):
            fail("forced removal left something behind")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reploy", required=True, type=Path, help="packaged CLI with embedded runtime")
    args = parser.parse_args()
    reploy = str(args.reploy.resolve(strict=True))
    host = os.environ.get("DOCKER_HOST") or docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}")[0]
    if not host.startswith("npipe:////./pipe/" if WINDOWS else "unix://"):
        parser.error(f"a local Docker engine is required, not {host}")
    # The engine must see this directory, so it follows TMPDIR. CI's engine sees
    # only its own scope. The default on macOS is below the /var link, which
    # Reploy refuses, so use the real path.
    workspace = Path(tempfile.mkdtemp(prefix="reploy-runs-")).resolve()
    relay, deployments = Relay(host, workspace), []

    def deploy(name, **options):
        deployment = Deployment.__new__(Deployment)
        deployments.append(deployment)
        deployment.__init__(reploy, workspace, name, **options)
        return deployment

    def timed(journey, *arguments):
        started = time.monotonic()
        journey(*arguments)
        print(f"pass {journey.__name__} ({time.monotonic() - started:.1f}s)", flush=True)

    try:
        one, two = deploy("first"), deploy("second", concurrent="no")
        for journey in (results_and_receipts, lost_client_and_stop, recovery_by_the_next_command, queued_run):
            timed(journey, one, two)
        relay.open()
        for journey, deployment in ((unconfirmed_create, one), (engine_away, two)):
            with through(relay, deployment):
                timed(journey, deployment, relay)
        timed(history_settings, one, two)
        timed(removal, one, two)
    finally:
        remaining = []
        for deployment in deployments:
            if not (deployment.stage / ".reploy" / "state.json").exists():
                continue  # removed, or never staged
            try:
                deployment.remove()
            except (AssertionError, subprocess.TimeoutExpired) as error:
                remaining.append(f"{deployment.stage}: {error}")
        if remaining:
            # The records there are the only way to find what is left.
            raise RuntimeError(f"kept {workspace}, because cleanup failed: {remaining}")
        shutil.rmtree(workspace)


if __name__ == "__main__":
    main()
