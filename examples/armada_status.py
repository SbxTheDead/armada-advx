"""
armada_status — a tiny, self-contained status/heartbeat helper for Armada
modules, with an "evil" colorama console theme.

Drop this next to your module and `from armada_status import Job`, or paste the
whole file at the top of a standalone module (Armada runs each module as one
script, so pasting is the reliable path on devices).

It does two things:
  1. Prints styled, colored progress to stdout (Armada captures the output tail,
     so it shows up in `armada deployment <id>` too).
  2. Best-effort POSTs a JSON status to whatever endpoint you set in
     ARMADA_REPORT_URL — your own dashboard, a webhook, wherever you watch jobs.
     Reporting never raises and never blocks the job: if the endpoint is down,
     the job keeps running.

Use only on infrastructure you own or are explicitly authorized to manage —
same rule Armada itself is built around.

    from armada_status import Job

    with Job("http_status") as job:
        job.step("resolving target")
        for i in range(1, 61):
            job.progress(i, 60, "probing")
            ...
        job.ok("all checks green")
"""

import json
import os
import socket
import sys
import time
import urllib.request

# --- colorama with a graceful fallback (bots may not have it installed) -------
try:
    from colorama import Fore, Style, init as _cinit

    _cinit(autoreset=True)
except Exception:  # colorama missing → no-op color codes, text still prints
    class _Null:
        def __getattr__(self, _):
            return ""

    Fore = Style = _Null()

# Evil palette: blood red, toxic green, bone grey, on the terminal's black.
BLOOD = Fore.RED + Style.BRIGHT
RUST = Fore.RED + Style.DIM
TOXIC = Fore.GREEN + Style.BRIGHT
BONE = Fore.WHITE + Style.DIM
WARN = Fore.YELLOW + Style.BRIGHT
RESET = Style.RESET_ALL

BANNER = r"""{r}
        ▄▄███████▄▄
      ▄█▓▓▓▓▓▓▓▓▓▓▓█▄
     █▓▓▓░░░░░░░░░▓▓▓█        {b}A R M A D A{r}
    █▓▓░░  ▄   ▄  ░░▓▓█       {k}░ job runner ░{r}
    █▓▓░░ ▐█▌ ▐█▌ ░░▓▓█
    █▓▓░░░  ▀▀▀  ░░░▓▓█       {t}> executing payload{r}
     █▓▓▓░░ ═══ ░░▓▓▓█
      ▀█▓▓▓▓▓▓▓▓▓▓▓█▀
        ▀▀███████▀▀
{x}"""


def _report(payload):
    """Best-effort status POST to ARMADA_REPORT_URL; swallows every error."""
    url = os.environ.get("ARMADA_REPORT_URL")
    if not url:
        return
    try:
        body = json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(
            url, data=body, headers={"Content-Type": "application/json"}
        )
        token = os.environ.get("ARMADA_REPORT_TOKEN")
        if token:
            req.add_header("Authorization", "Bearer " + token)
        urllib.request.urlopen(req, timeout=5).read()
    except Exception:
        pass  # reporting is never allowed to break the job


class Job:
    """A running module job: styled console output + status reporting."""

    def __init__(self, name, quiet=False):
        self.name = name
        self.host = socket.gethostname()
        self.system_id = os.environ.get("ARMADA_SYSTEM_ID", "")
        self.quiet = quiet
        self.started = time.time()

    # --- lifecycle ---------------------------------------------------------
    def __enter__(self):
        if not self.quiet:
            sys.stdout.write(
                BANNER.format(r=BLOOD, b=TOXIC, k=BONE, t=RUST, x=RESET)
            )
            sys.stdout.flush()
        self._emit("░▒▓", f"job '{self.name}' engaged on {self.host}", "running", BLOOD)
        return self

    def __exit__(self, exc_type, exc, tb):
        elapsed = time.time() - self.started
        if exc_type is not None:
            self._emit("✖", f"job died: {exc} ({elapsed:.1f}s)", "crashed", BLOOD)
        else:
            self._emit("✔", f"job complete in {elapsed:.1f}s", "stopped", TOXIC)
        return False  # never swallow the real exception

    # --- status calls you sprinkle through the module ----------------------
    def step(self, msg):
        self._emit("▸", msg, "running", BONE)

    def ok(self, msg):
        self._emit("✔", msg, "running", TOXIC)

    def warn(self, msg):
        self._emit("!", msg, "running", WARN)

    def error(self, msg):
        self._emit("✖", msg, "crashed", BLOOD)

    def progress(self, done, total, msg=""):
        pct = int(done * 100 / total) if total else 0
        filled = pct // 5
        bar = "█" * filled + "░" * (20 - filled)
        tail = f" {msg}" if msg else ""
        line = f"{RUST}▸ {BLOOD}[{TOXIC}{bar}{BLOOD}] {BONE}{pct:3d}%{tail}{RESET}"
        if not self.quiet:
            sys.stdout.write("\r" + line)
            sys.stdout.flush()
            if done >= total:
                sys.stdout.write("\n")
        # Report only at start/end/decade to avoid spamming the endpoint.
        if total and (done == total or done == 1 or pct % 10 == 0):
            _report(self._payload("progress", f"{pct}%{tail}", "running"))

    # --- internals ---------------------------------------------------------
    def _emit(self, glyph, msg, state, color):
        if not self.quiet:
            stamp = time.strftime("%H:%M:%S")
            print(f"{BONE}{stamp} {color}{glyph} {msg}{RESET}", flush=True)
        _report(self._payload(glyph, msg, state))

    def _payload(self, tag, msg, state):
        return {
            "job": self.name,
            "host": self.host,
            "system_id": self.system_id,
            "state": state,   # running | crashed | stopped (matches Armada states)
            "tag": tag,
            "message": msg,
            "ts": time.time(),
        }


if __name__ == "__main__":
    # Demo: `python armada_status.py`
    with Job("demo") as job:
        job.step("warming up the furnace")
        for i in range(1, 41):
            job.progress(i, 40, "burning")
            time.sleep(0.03)
        job.ok("target acquired")
        job.warn("thermal limit near")
