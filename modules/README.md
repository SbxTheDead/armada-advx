# Armada modules

A **module** is a small program the agent runs on a device. Two runtimes are
supported, chosen automatically from what you publish:

| Published as                  | Runtime | Runs how                                             |
| ----------------------------- | ------- | ---------------------------------------------------- |
| `<name>/<os>-<arch>` binaries | native  | native binary matching the device's CPU (no sandbox) |
| `<name>.py`                   | python  | the device's Python interpreter (no sandbox)         |

You never specify the runtime: the control plane resolves it from what's
published, and `GET /api/v1/modules` shows each module's runtime.

## A module is a daemon

This is the one thing to internalise. Armada runs modules **continuously**:

- The agent starts your module and supervises it.
- If it **exits — for any reason, including success** — that is reported as
  `crashed` and the agent restarts it with exponential backoff.
- It stops only when the operator removes its deployment. The agent then sends
  `SIGTERM` (and kills it if it doesn't go within the grace period), and reports
  `stopped`.

So a module **loops**; it does not run once and return. A one-shot script here
becomes a restart loop forever. If your work is genuinely one-shot (install a
package, rotate a file), do it at startup and then enter a supervision loop —
`src/ftp.c` is written exactly that way.

Handle `SIGTERM` if you need to flush or clean up on the way out.

## Layout

```
modules/
  src/              C sources for native modules (e.g. ftp.c)
  py/               Python module scripts (e.g. hello.py)
  dist/             what the control plane serves:
    <name>/<os>-<arch>   native builds
    <name>.py            python modules
  build-native.sh   cross-compile a C source into dist/<name>/<os>-<arch>
```

The control plane serves everything in `dist/` (configurable via
`ARMADA_MODULE_DIR`).

## Native modules (C) — the C path

Write normal C — it runs as a real native binary with full access, so it can use
the device shell directly via `system()`. Cross-compile it to a statically
linked binary per architecture; the agent downloads the build matching its own
CPU and runs it.

```c
int main(void) {
    ensure_installed();          /* one-time setup */
    for (;;) {                   /* then supervise: this is the steady state */
        if (!running()) start();
        sleep(30);
    }
}
```

Everything it prints is captured — the agent keeps a bounded **8 KiB tail** and
reports it with the service status, so a module that logs forever won't grow the
agent's memory. Arguments after the module name arrive as `argv[1:]`.

Publish under a per-module directory, one file per target:

```
modules/dist/ftp/
  linux-amd64
  linux-arm64
  linux-arm
  linux-mips
  linux-riscv64
  windows-amd64.exe
```

Build them with the cross-compile script (install the toolchains it lists
first — see the header of the script):

```bash
cd modules
./build-native.sh ftp src/ftp.c    # -> dist/ftp/<os>-<arch>
```

The agent requests `/agent/v1/modules/ftp?os=linux&arch=arm64`; if a device's
arch has no build, its service reports `crashed` with the list of available
targets. Tip: build against **musl** (e.g. toolchains from https://musl.cc) for
binaries that run across libc versions.

## Python modules

A Python module is just a script — no compilation. It runs with the device's
Python interpreter (`python3`, or `py` on Windows; override with
`ARMADA_PYTHON`), with full access. Its output is captured and its arguments
arrive as `sys.argv[1:]`. Like any module, it must loop rather than exit — see
`py/hello.py`.

Devices without Python report `crashed` with a clear "no Python interpreter
found" message. For universal reach on minimal devices, prefer a native module.

## Publishing & deploying

1. Put the artifact in the server's module dir (`modules/dist/` by default):
   a native module directory `<name>/<os>-<arch>`, or a `<name>.py` script.
2. List what's available and each one's runtime:
   ```bash
   curl -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/modules
   ```
3. Declare that it should run — on everything, or on a filtered subset:
   ```bash
   curl -X POST -H "Authorization: Bearer $TOKEN" \
        -H 'Content-Type: application/json' \
        -d '{"module":"ftp","region":"eu","tags":["db"]}' \
        $SERVER/api/v1/deployments
   ```
   Each matched agent downloads the module and starts supervising it.
4. Watch the fan-out — per-device state plus a running/crashed census:
   ```bash
   curl -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/deployments/<id>
   ```
5. Stop it everywhere by withdrawing the deployment:
   ```bash
   curl -X DELETE -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/deployments/<id>
   ```

> Modules run with the agent's privileges and are **not sandboxed** —
> allowlisting, approval gates, and sandboxing are deferred to production
> hardening.
