"""Start the command without the caller's Python files.

Import nothing else here. PYTHONPATH and the current directory can hold a module
with any name, and importing it would run it.
"""

import os
import sys


def main():
    if not sys.flags.isolated:
        os.execv(sys.executable, [sys.executable, "-I", "-m", "reploy_agent_sandbox", *sys.argv[1:]])
    from .command import main as run

    return run()
