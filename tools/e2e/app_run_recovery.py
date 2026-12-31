#!/usr/bin/env python3
"""App run recovery through the real CLI and a real local Docker engine.

It loses clients on purpose, then checks what `reploy runs` reports against the
engine itself. It uses no credentials and removes only what it created.
"""

import argparse
import contextlib
import json
import os
from pathlib import Path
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
    return subprocess.run(["docker", *arguments], check=True, capture_output=True, text=True, timeout=WAIT).stdout.split()


class Relay:
    """A second socket for the engine that can stall, go away and come back."""

    def __init__(self, engine, path):
        self.engine, self.path, self.server, self.stalled = engine, path, None, False

    def open(self):
        self.held = []
        self.server = socket.socket(socket.AF_UNIX)
        self.server.bind(str(self.path))
        self.server.listen(64)
        threading.Thread(target=self.accept, args=(self.server,), daemon=True).start()

    def accept(self, server):
        while True:
            try:
                client, _ = server.accept()
            except OSError:
                return
            if self.stalled:
                self.held.append(client)  # connected, but never answered
                continue
            upstream = socket.socket(socket.AF_UNIX)
            upstream.connect(self.engine)
            for source, target in ((client, upstream), (upstream, client)):
                threading.Thread(target=self.copy, args=(source, target), daemon=True).start()

    @staticmethod
    def copy(source, target):
        with contextlib.suppress(OSError):
            while data := source.recv(65536):
                target.sendall(data)
        with contextlib.suppress(OSError):
            target.shutdown(socket.SHUT_WR)

    def close(self):
        # Removing the path is enough: the CLI connects anew for each request.
        self.path.unlink()
        self.server.close()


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

    def cli(self, *arguments, code=0, env=None):
        command = [self.reploy, *arguments, "--dir", str(self.stage)]
        result = subprocess.run(command, env=env or self.env, capture_output=True, text=True, timeout=600)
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
        result = subprocess.run(command, env=self.env, capture_output=True, text=True, timeout=120)
        if result.returncode != code:
            fail(f"app exited {result.returncode}, expected {code}:\n{result.stdout}\n{result.stderr}")
        return receipt.read_text().strip()

    @contextlib.contextmanager
    def client(self, script, *options, env=None, ready=True):
        """Start an app client and give its process and run ID."""
        self.attempt += 1
        receipt, log = self.root / f"attempt-{self.attempt}.runid", self.root / f"attempt-{self.attempt}.log"
        command = [self.reploy, "app", "--dir", str(self.stage), "--run-id-file", str(receipt), *options, "run", "--", script]
        with log.open("w") as stream:
            process = subprocess.Popen(command, env=env or self.env, stdin=subprocess.DEVNULL, stdout=stream, stderr=subprocess.STDOUT)
        try:
            def started():
                if process.poll() is not None:
                    fail(f"client ended early: {log.read_text()}")
                return receipt.exists() and (not ready or "READY" in log.read_text())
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


def unconfirmed_create(one, _):
    """Hold back `docker create`, lose the client, and create it later or never."""
    tools, marker, real = one.root / "tools", one.root / "create.sh", shutil.which("docker")
    tools.mkdir()
    fake = tools / "docker"
    fake.write_text(f"""#!/usr/bin/env python3
import os, shlex, sys, time
parent = os.getppid()
if sys.argv[1] == "create":
    kept = {{k: v for k, v in os.environ.items() if k.startswith("DOCKER_")}}
    text = " ".join(f"{{k}}={{shlex.quote(v)}}" for k, v in kept.items()) + " " + shlex.join([{real!r}, *sys.argv[1:]])
    with open({str(marker)!r} + ".tmp", "w") as out:
        out.write(text)
    os.rename({str(marker)!r} + ".tmp", {str(marker)!r})
    while os.getppid() == parent:
        time.sleep(.1)
    sys.exit(1)
os.execv({real!r}, ["docker", *sys.argv[1:]])
""")
    fake.chmod(0o755)
    env = dict(one.env, PATH=f"{tools}{os.pathsep}{one.env['PATH']}")

    def lose_during_create():
        marker.unlink(missing_ok=True)
        with one.client(HOLD, env=env, ready=False) as (process, run_id):
            until(marker.exists, "the create request")
            started = time.monotonic()
            expect(one.runs("list", "--timeout", "1s", code=1), "busy deployment", error_codes=["request-timeout"])
            if time.monotonic() - started > 5:
                fail("the time limit was not kept")
            process.kill()
            process.wait(timeout=WAIT)
        stop = one.runs("stop", run_id, code=1)
        expect(stop, "stop without a container", action="none", complete=False, error_codes=["uncertain-create"])
        return run_id, marker.read_text()

    late, create = lose_during_create()
    subprocess.run(["sh", "-c", create], check=True, capture_output=True, timeout=WAIT)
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
    appeared = subprocess.run(["sh", "-c", create], check=True, capture_output=True, text=True, timeout=WAIT).stdout.strip()
    try:
        one.app("echo READY")
        expect(one.runs("stop", gone), "stop of an abandoned run", action="none", complete=False)
        expect(one.runs("inspect", gone), "abandoned run", availability="abandoned", cleanup_state="unknown")
        if containers(gone, "--all") != [appeared]:
            fail("Reploy touched the container of an abandoned run")
    finally:
        docker("rm", "--force", appeared)


def engine_away(two, relay):
    direct = two.env
    two.env = dict(direct, DOCKER_HOST=f"unix://{relay.path}", DOCKER_CONTEXT="")
    try:
        lost = two.lose()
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
        relay.stalled = False
        if not relay.path.exists():
            relay.open()
        two.env = direct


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
    if os.name != "posix":
        parser.error("this harness kills clients with POSIX signals and uses a Unix socket")
    reploy = str(args.reploy.resolve(strict=True))
    host = os.environ.get("DOCKER_HOST") or docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}")[0]
    if not host.startswith("unix://"):
        parser.error(f"a local Docker socket is required, not {host}")
    # The engine must see this directory, so it follows TMPDIR. CI's engine sees
    # only its own scope. The default on macOS is below the /var link, which
    # Reploy refuses, so use the real path.
    workspace = Path(tempfile.mkdtemp(prefix="reploy-runs-")).resolve()
    relay, deployments = Relay(host.removeprefix("unix://"), workspace / "engine.sock"), []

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
        for journey in (results_and_receipts, lost_client_and_stop, recovery_by_the_next_command, queued_run, unconfirmed_create, history_settings):
            timed(journey, one, two)
        relay.open()
        timed(engine_away, two, relay)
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
