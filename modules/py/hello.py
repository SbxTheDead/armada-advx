#!/usr/bin/env python3
"""hello.py — example Armada Python module.

An Armada module is a DAEMON. The agent starts it and supervises it: if it
exits, the agent restarts it with backoff, and it only stops when the operator
removes its deployment. So a module loops rather than running once and exiting —
an exit is reported as a crash.

It runs on the device with the device's Python interpreter, with full access.
Everything it prints is captured (the agent keeps a bounded tail) and reported
with its status. Arguments after the module name arrive as sys.argv[1:].

Publish it by dropping it into the server's module dir as <name>.py, then:
    curl -X POST $SERVER/api/v1/deployments -d '{"module":"hello"}'
"""
import platform
import signal
import subprocess
import sys
import time

REPORT_INTERVAL_SECONDS = 30

_running = True


def _stop(signum, frame):  # noqa: ARG001
    """The agent sends SIGTERM when the deployment is removed; exit cleanly."""
    global _running
    _running = False


def hostname() -> str:
    try:
        out = subprocess.run(["hostname"], capture_output=True, text=True, timeout=10)
        return out.stdout.strip()
    except Exception as exc:  # noqa: BLE001
        return f"unavailable ({exc})"


def main() -> int:
    signal.signal(signal.SIGTERM, _stop)
    signal.signal(signal.SIGINT, _stop)

    print(f"armada python module on {platform.system()} {platform.machine()}")
    print(f"python {sys.version.split()[0]}, args={sys.argv[1:]}")
    sys.stdout.flush()

    # The loop is the steady state: returning would be reported as a crash and
    # the agent would restart us.
    while _running:
        print(f"hostname: {hostname()}, up at {time.strftime('%H:%M:%S')}")
        sys.stdout.flush()
        time.sleep(REPORT_INTERVAL_SECONDS)

    print("armada: stopping on signal")
    return 0


if __name__ == "__main__":
    sys.exit(main())
