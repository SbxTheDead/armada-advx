# Armada

A CLI-first fleet-management platform for infrastructure you own or are
explicitly authorized to administer: VPSes, dedicated servers, homelab nodes,
SBCs, edge devices, and lab machines.

There is **no web dashboard**. You manage and monitor the fleet entirely from
the terminal with the `armada` CLI, which runs anywhere that can reach the
control plane — including directly on your VPS.

The platform is deliberately transparent: the agent only **observes and
reports** (inventory, health, metrics) and runs **administrator-approved**
maintenance tasks. It contains no persistence, stealth, credential harvesting,
privilege escalation, or defense-evasion behaviour by design.

---

## Components

| Binary          | Runs on          | Role                                                              |
| --------------- | ---------------- | ---------------------------------------------------------------- |
| `armada-server` | your VPS         | Control plane. Stores fleet state, ingests agent telemetry.      |
| `armada`        | anywhere         | Operator CLI. Register, inspect, and live-monitor devices.       |
| `armada-agent`  | each managed box | Enrolls, then reports inventory + heartbeats; runs approved jobs. |

```
   operator terminal                VPS                        managed devices
  ┌────────────────┐        ┌──────────────────┐            ┌────────────────┐
  │  armada  (CLI) │──REST──▶│   armada-server  │◀──REST────│  armada-agent  │ × N
  └────────────────┘        │   (control plane)│            └────────────────┘
        ▲                    └──────────────────┘                   │
        │  X-Tenant-ID + operator token          bearer API key ────┘
        └──────────────── you ────────────────────────────────────
```

Both the CLI and the agents speak the same REST API. The CLI authenticates as
an **operator** (bearer operator token + `X-Tenant-ID`); each agent
authenticates with a per-device **API key** it receives once, at enrollment.

---

## Architecture

Clean/hexagonal layering — dependencies point inward, transport and storage are
swappable adapters:

```
cmd/                    entrypoints (armada-server, armada, armada-agent)
internal/
  domain/               entities + invariants (System, Heartbeat, Inventory…)
  service/              use cases (join, ingest, health, keys) — the core
  store/                persistence ports (interfaces)
    memory/             in-memory adapter (default; used by tests)
  httpapi/              REST transport adapter (server side)
  wire/                 custom binary protocol (agent heartbeat channel)
  tlsca/                internal CA: TLS/mTLS identities for both transports
  eventbus/             in-process push hub (SSE task wakes)
  dispatch/             cross-node task-wake bridge (NATS; -tags nats)
  signing/              Ed25519 module signing/verification
  opclient/             operator REST client (used by the CLI)
  agent/                agent run loop + control-plane client
    inventory/          read-only host inventory collector
  config/               env-driven configuration
migrations/             PostgreSQL schema
deploy/                 Dockerfile + docker-compose
```

`internal/service` knows nothing about HTTP or SQL. Swapping the in-memory store
for PostgreSQL, or adding a gRPC transport, touches only the adapter layer.

### Health model

Health is derived, not stored as ground truth: a system is `healthy` when it has
beaconed within 3 heartbeat intervals and self-reports OK, `degraded` when it
beacons but reports a problem, and `offline` once it misses that window. The CLI
recomputes it at read time, so a box that stops beaconing shows `offline` even
if nothing wrote to it.

---

## Quick start

Requires Go 1.26+.

```bash
# 1. Build the three binaries into ./bin
make build

# 2. Run the control plane. State is served from RAM; set ARMADA_STATE_FILE to
#    keep it across restarts/reboots (zero external deps either way).
ARMADA_OPERATOR_TOKEN=op-secret ARMADA_STATE_FILE=./armada-state.json ./bin/armada-server

# 3. In another shell, point the CLI at it
export ARMADA_SERVER_URL=http://localhost:8080
export ARMADA_OPERATOR_TOKEN=op-secret
export ARMADA_TENANT_ID=acme

# 4. Create a reusable join key (this prints a one-liner)
./bin/armada join-token create --name fleet --region eu-west

# 5. On each device/VM, run that one-liner — it self-installs and self-registers
wget -qO- 'http://<vps>:8080/manage?join=<key>' | sh

# 6. Watch the fleet live
./bin/armada monitor
```

---

## Binding a device or VM (one command)

The control plane hosts the agents and installs them for you — no manual
copying or per-architecture fiddling.

### Zero-touch: one reusable join key for the whole fleet (recommended)

Generate a key once. It never expires and binds any number of devices, so you
can bake it into a cloud-init snippet, a Dockerfile, an IoT image, or an Ansible
role and every machine self-registers on first boot.

```bash
# once, on the operator side:
armada join-token create --name fleet --region eu-west --tag iot
```

That prints a reusable command. Run it on any device or VM:

```bash
# Linux / macOS / BSD:
wget -qO- 'http://<vps>:8080/manage?join=<key>' | sh

# Windows (PowerShell, as Administrator):
iwr -useb 'http://<vps>:8080/manage/install.ps1?join=<key>' | iex
```

The installer detects the host (`uname -s` / `uname -m`, or
`$PROCESSOR_ARCHITECTURE` on Windows), downloads the matching agent, installs it
as a service (**systemd**, **OpenRC**, or a `nohup` fallback on Linux; a
**Scheduled Task** on Windows), and **auto-registers** the device — no prior
`systems register`. It picks up the key's group presets (project/region/tags),
and appears in `armada monitor`.

Devices are deduplicated by a stable machine id (`/etc/machine-id`,
Windows `MachineGuid`), so re-installs, reboots, and IP changes never create a
duplicate. Set `ARMADA_MACHINE_ID` to override it on cloned images/containers.

Manage keys with `armada join-token list` and `armada join-token revoke <id>`.
Options: `--approval manual` (device lands `pending` until `armada systems
approve <id>`), `--max-uses N`, and `--ttl` if you *do* want it to expire.

Devices are added by running a join key's one-liner on them — there is no manual
registration step.

> **Dev note:** join keys are currently **not required**. An agent with no
> `ARMADA_JOIN_TOKEN` is enrolled openly under `ARMADA_DEFAULT_TENANT` (default
> `default`), so any device that can reach the server joins. The control plane
> logs a loud `OPEN ENROLLMENT` warning at startup. This is a development
> convenience — the join-token machinery is intact, and requiring keys again is a
> one-line change in `httpapi.handleJoin` (reject an empty token). **Do not run
> open enrollment on a server exposed to untrusted networks.**

The running agent presents itself to process viewers as **`MANAGEMENT AGENT`**
— that's the name you'll see in `htop`, `ps`, and `top` on Linux.

### Serving specific binaries

The server exposes every build directly, so you can also just grab a binary:

| Route                          | Serves                                   |
| ------------------------------ | ---------------------------------------- |
| `GET /manage`                  | auto-detecting POSIX installer script    |
| `GET /manage/install.ps1`      | auto-detecting Windows installer         |
| `GET /manage/{arch}`           | Linux binary by alias (`x86`, `x86_64`, `arm64`, `armv7`, `riscv64`, `ppc64le`, `s390x`, `mips64le`, `loong64`, …) |
| `GET /manage/bin/{os}/{arch}`  | exact target, e.g. `/manage/bin/darwin/arm64` |

The `armada-server` serves these from its agent-distribution directory
(`ARMADA_AGENT_DIST_DIR`, default `bin/agents`). Populate it with `make agents`;
the Docker image bakes every target in automatically.

---

## Encrypted transport (TLS + mTLS)

Both channels — the REST API and the binary wire protocol — run over TLS, and
agents authenticate with **mutual TLS**: a client certificate the control plane
issues to each device at join.

Turn it on with one setting. The control plane provisions its own CA and server
certificate on first boot and reuses them afterwards:

```bash
ARMADA_TLS_DIR=/var/lib/armada/tls \
ARMADA_TLS_HOSTS=armada.example.com,10.0.0.5 \
ARMADA_TLS_REQUIRE_CLIENT_CERT=true \
ARMADA_OPERATOR_TOKEN=op-secret \
./bin/armada-server
```

Or provision the material explicitly, which is the same thing scripted:

```bash
armada tls init --host armada.example.com,10.0.0.5   # writes tls/{ca,server}.{crt,key}
```

Agents need no certificate ceremony. At join, the agent generates a keypair,
sends only a CSR, and receives back a client certificate naming the system it
was assigned plus the CA to verify the control plane — both persisted in its
`0600` state file. The private key never leaves the device.

### What this buys you

| Property | How |
| -------- | --- |
| Nobody can read agent traffic | TLS 1.2+ on REST *and* the binary channel |
| Nobody can tamper with a task in flight | TLS integrity, plus [module signing](#signing-modules-optional-recommended) |
| A stolen API key is not enough | The key must arrive on a connection presenting that system's certificate |
| A device can't impersonate another | The CA names the certificate; a device's requested subject is ignored |
| Agents can't be MITM'd | They verify the control plane against the CA pinned at join |

The bearer API key still exists and is still checked — mTLS is layered on top of
it, not instead of it. Both must agree, and they are bound to the same system.

> **Why TLS rather than a custom encrypted protocol:** a binary wire format is an
> efficiency choice and carries no security properties on its own — the previous
> plaintext wire channel was *less* protected than HTTPS. Confidentiality,
> integrity, and peer authentication are exactly what TLS provides, in an
> audited standard-library implementation. Armada keeps its compact binary
> framing for telemetry and runs it *over* TLS, rather than reinventing the
> cryptography.

Onboarding stays reachable without a certificate — a new device does not have
one yet — so `/agent/v1/join`, `/manage...`, and `/healthz` accept certless
connections while every authenticated agent route demands mTLS.

| Env (server) | Purpose |
| ------------ | ------- |
| `ARMADA_TLS_DIR` | Provision + reuse CA and server cert here (the one-setting path) |
| `ARMADA_TLS_HOSTS` | DNS names/IPs the server is reached at (SANs) |
| `ARMADA_TLS_REQUIRE_CLIENT_CERT` | Enforce mTLS on agent routes |
| `ARMADA_TLS_CERT` / `ARMADA_TLS_KEY` | Bring your own server certificate |
| `ARMADA_TLS_CA_CERT` / `ARMADA_TLS_CA_KEY` | Bring your own CA (the key signs agent certs) |

| Env (agent + CLI) | Purpose |
| ----------------- | ------- |
| `ARMADA_TLS_CA_CERT` | Trust anchor. Agents learn it at join; the **CLI must be given it** (or `--ca-cert`) to talk to a TLS control plane |
| `ARMADA_TLS_CLIENT_CERT` / `ARMADA_TLS_CLIENT_KEY` | Pre-issued client cert, for agents enrolled out of band (CLI: `--client-cert` / `--client-key`) |
| `ARMADA_TLS_INSECURE` | Skip verification — **development only** (CLI: `--insecure`) |

Need a certificate outside enrollment (a relay, a test rig)?
`armada tls issue-client --cn <system-id> --tenant <tenant>`.

---

## Running work on devices (modules)

Beyond seeing devices, you can *act* on them by running **modules** — small
programs the agent executes on each device. Two runtimes are supported, and
`armada run <name>` picks whichever the module was published as:

| Runtime  | Author in     | How it runs on the device                              |
| -------- | ------------- | ------------------------------------------------------ |
| `native` | C (gcc/clang) | cross-compiled per-arch binary, run directly (fastest) |
| `python` | Python        | the device's `python3` interpreter                     |

The **native** path is the one to reach for with C: write normal C, cross-compile
it to a static binary per architecture, and the agent downloads the build
matching its own CPU:

```c
// modules/src/ftp.c — normal C, uses the device shell directly
#include <stdlib.h>
int main(void) { return system("apt-get install -y vsftpd"); }
```

```bash
cd modules && ./build-native.sh ftp src/ftp.c   # -> dist/ftp/<os>-<arch>
armada modules                 # ftp shows runtime "native" + its arch builds
armada run ftp --all           # every device pulls its arch's binary and runs it
armada run backup --tag prod    # a Python module (modules/dist/backup.py), prod only
armada jobs get <id>           # per-device exit codes + captured output
```

Under the hood: `run` creates a **job** that fans out to one **task** per matched
device; each agent polls, downloads the module (native fetches its own
`os/arch`), runs it with the matching runtime, and returns the exit code plus
captured stdout/stderr. See [`modules/README.md`](modules/README.md) for both
build/publish flows.

### Signing modules (optional, recommended)

Modules run with the agent's privileges and are not sandboxed, so a compromised
control plane or a tampered module in transit could otherwise push arbitrary
code to the fleet. Armada closes that with **detached Ed25519 signatures**: the
operator signs each artifact with a private key, and agents that are configured
with the matching public key **refuse to run anything unsigned or invalid**.

```bash
# 1. Generate a keypair (once). Keep the private key secret.
armada keygen

# 2. Sign a module artifact (or a whole directory tree). Writes <file>.sig
#    next to each artifact; the server serves it automatically.
armada module sign modules/dist/ftp --key <private-key>
#    (or export ARMADA_SIGNING_KEY=<private-key> and omit --key)

# 3. Trust the public key on each agent. When set, signing is enforced:
#    an unsigned or invalid module is refused and the task fails closed.
ARMADA_MODULE_PUBKEYS=<public-key> armada-agent      # comma-separate to rotate
```

When `ARMADA_MODULE_PUBKEYS` is unset the agent runs modules as before (no
enforcement), so signing is opt-in per fleet. The server attaches the detached
signature as an `X-Armada-Signature` response header when a `<artifact>.sig`
file exists alongside the artifact; the agent verifies it against its trusted
keys before executing. Keys and signatures are standard base64 for easy
transport in env vars and config.

> Modules still run with the agent's privileges and are not sandboxed —
> allowlisting, approval gates, and sandboxing are deferred to production
> hardening. Signing closes the code-authenticity gap.

---

## CLI reference

```
armada join-token create [--name --project --region --environment --provider --tag --approval auto|manual --max-uses N --ttl D]
armada join-token list   [--json]
armada join-token revoke <id>
armada systems list      [--region --health --lifecycle --project --provider --tag --limit] [--json]
armada systems get       <id> [--json]
armada systems inventory <id>
armada systems approve   <id>                         # activate a manual-approval join
armada run <module>      [--all | --region --tag --project ...] [--arg k=v ...] [--wait]
armada jobs list
armada jobs get|watch    <id>
armada modules
armada keygen                                         # generate an Ed25519 module-signing keypair
armada module sign       <file|dir> [--key <private-key>]   # sign artifacts (or ARMADA_SIGNING_KEY)
armada tls init          --host <dns,ip,...> [--dir tls] [--ca-ttl D] [--cert-ttl D]
armada tls issue-client  --cn <system-id> [--tenant <id>] [--dir tls] [--out .] [--ttl D]
armada monitor           [--interval 5s] [--once] [--region --health ...]
armada version
```

Devices are onboarded by running the one-liner on the device; there is no manual
`register` command. (A join key is optional right now — see the dev note under
"Binding a device" — so the one-liner works with or without one.)

Global config (env, overridable per command with `--server` / `--token` /
`--tenant`):

| Env                     | Purpose                                    |
| ----------------------- | ------------------------------------------ |
| `ARMADA_SERVER_URL`     | control-plane base URL                     |
| `ARMADA_OPERATOR_TOKEN` | operator bearer token                      |
| `ARMADA_TENANT_ID`      | tenant to operate within (**required**)    |

### `monitor`

Auto-refreshing terminal view of the whole fleet — health dot, name, CPU%, mem,
disk, uptime, last check-in, agent version. `--once` prints a single snapshot
(useful in scripts); otherwise it refreshes every `--interval` until Ctrl-C.

---

## REST API (backs the CLI)

Operator endpoints require `Authorization: Bearer <operator-token>` and
`X-Tenant-ID`:

| Method | Path                                  | Purpose                        |
| ------ | ------------------------------------- | ------------------------------ |
| GET    | `/api/v1/systems`                     | list / filter devices          |
| GET    | `/api/v1/systems/{id}`                | device detail (live health)    |
| GET    | `/api/v1/systems/{id}/inventory`      | latest inventory snapshot      |
| GET    | `/api/v1/systems/{id}/metrics`        | latest heartbeat metrics       |
| POST   | `/api/v1/systems/{id}/approve`        | approve a manual-join device   |
| POST   | `/api/v1/join-tokens`                 | create a reusable join key     |
| GET    | `/api/v1/join-tokens`                 | list join keys                 |
| DELETE | `/api/v1/join-tokens/{id}`            | revoke a join key              |
| GET    | `/api/v1/modules`                     | list dispatchable modules      |
| POST   | `/api/v1/jobs`                        | run a module on matched devices|
| GET    | `/api/v1/jobs` · `/api/v1/jobs/{id}`  | job list / detail + results    |

Agent endpoints:

| Method | Path                            | Auth              | Purpose                    |
| ------ | ------------------------------- | ----------------- | -------------------------- |
| POST   | `/agent/v1/join`                | join key (body)   | self-register → API key    |
| POST   | `/agent/v1/heartbeat`           | agent bearer key  | liveness + metrics         |
| POST   | `/agent/v1/inventory`           | agent bearer key  | upload inventory           |
| GET    | `/agent/v1/tasks`               | agent bearer key  | claim pending tasks        |
| POST   | `/agent/v1/tasks/{id}/result`   | agent bearer key  | report task result         |
| GET    | `/agent/v1/modules/{name}`      | agent bearer key  | download a module (native `?os=&arch=`, or python) |

Unauthenticated: `GET /healthz`, `GET /readyz`, `GET /manage...` (install).

### Security notes

- Join keys and agent API keys are stored only as SHA-256 hashes; plaintext is
  shown exactly once.
- Operator token and join keys are compared in constant time.
- Join keys are revocable, dedupe devices by stable machine id, and support
  optional expiry, use caps, and a manual-approval gate.
- Agents can only report for the system their key is bound to; a client-supplied
  `system_id` on heartbeat/inventory is ignored in favour of the authenticated
  identity.
- Modules can be **Ed25519-signed**; agents configured with the trusted public
  key (`ARMADA_MODULE_PUBKEYS`) refuse to run anything unsigned or tampered, so
  a compromised control plane or relay cannot push arbitrary code to the fleet.
- Both transports run over **TLS**, and agents authenticate with **mTLS** using a
  certificate issued at join. The certificate subject is bound to the system its
  API key resolves to, so a leaked key cannot be replayed from another machine.
  See [Encrypted transport](#encrypted-transport-tls--mtls).
- The scaffold's operator auth (static token + `X-Tenant-ID`) is the seam where
  full OAuth2/OIDC + RBAC plugs in without touching the service layer.

---

## Deployment

```bash
# Build a static, non-root server image and run it with Postgres + Redis:
cd deploy
ARMADA_OPERATOR_TOKEN=change-me docker compose up --build
```

The `armada` CLI is baked into the image:

```bash
docker compose exec server armada systems list
```

### Durable state + autostart on reboot

The control plane keeps fleet state (systems, join keys, agent identities, jobs)
in RAM for speed, but set `ARMADA_STATE_FILE` and it snapshots that state to disk
on an interval and on shutdown, reloading it on boot — so a restart or reboot
keeps the whole fleet, and every enrolled agent keeps authenticating. Tune the
flush cadence with `ARMADA_SNAPSHOT_INTERVAL` (default `5s`); a hard crash loses
at most that window, a clean restart loses nothing.

To autostart the server on every boot:

```bash
# Linux (systemd) — state at /var/lib/armada/state.json:
sudo install -m0755 bin/armada-server /usr/local/bin/armada-server
sudo mkdir -p /etc/armada
sudo install -m0600 deploy/armada-server.env.example /etc/armada/server.env   # then edit the token
sudo cp deploy/armada-server.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now armada-server
```

```powershell
# Windows (Administrator) — state at %ProgramData%\Armada\state.json:
.\deploy\install-server-service.ps1 -OperatorToken 'change-me'
```

Both register the server to launch at startup and persist state across reboots.

### Multi-node dispatch (NATS)

Task dispatch is **push-based**: creating a job wakes the target agents
immediately rather than waiting for their next poll. On a single control-plane
node that happens in-process, with zero dependencies, and needs no configuration.

Scaling past one node introduces a gap: an agent holds its push connection to
exactly one node, but the job targeting it may be created on any node. Point the
fleet at NATS and every wake fans out to all nodes; whichever one holds that
agent's connection delivers it.

```bash
make server-nats                                   # build with the NATS adapter
ARMADA_NATS_URL=nats://nats.internal:4222 ./bin/armada-server
```

```
  operator ──▶ node A  (creates job, publishes wake)
                  │
                NATS
               ╱      ╲
          node A       node B ──▶ agent  (holds its stream; delivers)
```

| Env | Purpose |
| --- | ------- |
| `ARMADA_NATS_URL` | NATS endpoint. Unset = in-process dispatch (single node) |
| `ARMADA_NATS_SUBJECT_PREFIX` | Namespace subjects on a shared cluster (default `armada`) |

The adapter sits behind the same `Notifier` interface the in-process hub
implements, so nothing in the service layer knows which is in use. It is
compiled in only with `-tags nats` (`make server-nats`) — **the default build
remains standard-library-only**, and a single-node fleet pays nothing for it. A
binary built without it will refuse to start with `ARMADA_NATS_URL` set rather
than silently falling back to poll-only.

If NATS goes away, dispatch degrades rather than breaking: wakes are still
delivered to agents on the local node, the connection retries forever, and the
agent poll ticker remains the backstop everywhere else. Wakes carry no payload —
the task is still fetched over the authenticated API — so a duplicate or lost
wake costs at most one poll interval, never a lost job.

### Cross-compiling agents

The agent is pure Go and cross-compiles to the full architecture matrix
(x86/amd64, arm/arm64, riscv64, mips64le, ppc64le, s390x, …) across Linux,
Windows, macOS, and the BSDs:

```bash
make agents   # writes bin/agents/armada-agent-<os>-<arch>
```

---

## Build & test

```bash
make test     # unit + HTTP integration tests (in-memory, no external services)
make vet      # go vet
make cover    # coverage summary
```

The test suite exercises the full flow — create join key → device joins →
heartbeat → health transition → offline detection — both at the service layer
and end-to-end through the real HTTP router.

---

## Status & roadmap

Implemented and verified end-to-end today: control plane, operator CLI,
management agent, zero-touch join (reusable keys, auto-register, machine-id
dedupe, approval gate), heartbeat/health, **real per-platform metrics**
(CPU/mem/disk/load/net/temp on Linux, CPU/mem/disk on Windows), inventory,
live monitor, self-hosting one-command install (`/manage`, auto OS/arch
detection, systemd/OpenRC/Scheduled-Task), `MANAGEMENT AGENT` process name,
**module execution** (task channel: `armada run <module>` fans out to devices;
modules are native C binaries or Python scripts, run per-device with results
returned), **durable snapshot persistence** (RAM-speed store that survives
restarts/reboots via `ARMADA_STATE_FILE`), **Ed25519 module signing** (agents
refuse unsigned/tampered modules when a trusted key is configured),
**encrypted transport** (TLS on both REST and the binary channel, with mTLS
client certificates issued to each agent at join and bound to its system),
**push-based dispatch** (in-process by default; NATS for multi-node fan-out via
`make server-nats`), Docker packaging, cross-compilation across the architecture
matrix. The default build has zero external dependencies (standard library
only); NATS is the single opt-in dependency, compiled in with `-tags nats`.

Designed-for and next up (adapter-layer work, no core changes):

- PostgreSQL store adapter (schema already in `migrations/`) + Redis cache
- gRPC transport alongside REST; Go/Python SDKs
- OAuth2/OIDC + RBAC operator auth; audit log
- Certificate rotation + revocation (CRL/OCSP) for long-lived fleets
- Prometheus metrics + OpenTelemetry tracing
- Approved-maintenance-task execution + file upload/download with resume
