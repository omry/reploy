"""The reploy-agent-sandbox command."""

import argparse
import json
import os
import resource
import shutil
import signal
import sys

from .errors import Invalid
from .generate import find_reploy, generate, output_directory

PROCESSOR_SECONDS = 30
STOP_SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP, signal.SIGXCPU)
GENERATE = """\
Combine a configuration, check it and write an ordinary Reploy blueprint.

This reads local files only. It starts no container or agent, downloads nothing
and needs no account. Existing files are never changed.
"""


class Stopped(BaseException):
    """A signal asked this command to stop."""


def parser():
    top = argparse.ArgumentParser(prog="reploy-agent-sandbox", description="Prepare isolated coding agents with Reploy.", allow_abbrev=False)
    commands = top.add_subparsers(dest="operation", required=True, metavar="COMMAND")
    command = commands.add_parser(
        "generate", help="write a blueprint from a configuration", description=GENERATE,
        formatter_class=argparse.RawDescriptionHelpFormatter, allow_abbrev=False,
    )
    command.add_argument("--config", default="sandbox.yaml", metavar="FILE", help="configuration file (default: ./sandbox.yaml)")
    command.add_argument("--out", metavar="NEW_DIR", help="output directory; it must not exist")
    command.add_argument("--reploy", default="reploy", metavar="FILE", help="Reploy command that checks the blueprint (default: from PATH)")
    command.add_argument("--json", action="store_true", help="print one JSON result")
    command.add_argument("overrides", nargs="*", metavar="OVERRIDE", help="change one value (key=value) or select an option (group=option)")
    return top


def run(arguments):
    directory = None
    result = {"schema_version": 1, "operation": arguments.operation, "outcome": "ok", "directory": None, "artifacts": None, "error": None}
    try:
        reploy = find_reploy(arguments.reploy)
        if not os.path.isfile(arguments.config):
            raise Invalid(f"no configuration file at {os.path.abspath(arguments.config)}")
        directory = output_directory(arguments.config, arguments.out)
        print(f"Output: {directory}", file=sys.stderr)
        result["artifacts"] = generate(arguments.config, arguments.overrides, directory, reploy)
        result["directory"] = str(directory)
        code = 0
    except Invalid as error:
        result.update(outcome="invalid", error={"message": str(error)})
        code = 2
    except OSError as error:
        result.update(outcome="operation-failed", error={"message": str(error)})
        code = 5
    except Stopped as stopped:
        if str(stopped) == "SIGXCPU":
            message = f"the input needs more than {PROCESSOR_SECONDS} seconds of processor time; look for references that grow"
            result.update(outcome="invalid", error={"message": message})
            code = 2
        else:
            result.update(outcome="interrupted", error={"message": f"stopped by {stopped}"})
            code = 7
    finally:
        if directory is not None and result["directory"] is None:
            shutil.rmtree(directory)  # this call created it
    if arguments.json:
        print(json.dumps(result, ensure_ascii=False))
    elif code:
        print(f"reploy-agent-sandbox: {result['error']['message']}", file=sys.stderr)
    else:
        print(f"Blueprint: {result['artifacts']['blueprint']}")
        print(f"Sources: {result['artifacts']['sources']}")
    return code


def _stop(number, _frame):
    for other in STOP_SIGNALS:
        signal.signal(other, signal.SIG_IGN)  # let the cleanup finish
    raise Stopped(signal.Signals(number).name)


def main():
    # Turn these into an ordinary error, so that the new directory is removed. The
    # processor limit ends references that grow without end.
    for number in STOP_SIGNALS:
        signal.signal(number, _stop)
    _, hard = resource.getrlimit(resource.RLIMIT_CPU)
    soft = PROCESSOR_SECONDS if hard == resource.RLIM_INFINITY else min(PROCESSOR_SECONDS, max(1, hard - 1))
    resource.setrlimit(resource.RLIMIT_CPU, (soft, hard))
    return run(parser().parse_args())
