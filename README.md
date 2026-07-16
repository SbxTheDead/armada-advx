# Armada

An API-first fleet-management platform for infrastructure you own or are
explicitly authorized to administer: VPSes, dedicated servers, homelab nodes,
SBCs, edge devices, and lab machines.

There is **no web dashboard**. You manage and monitor the fleet entirely
through the REST API — from `curl`, a script, or whatever client you prefer —
or through the bundled [`armada` operator CLI](#operator-cli), a thin,
stateless wrapper over that same API.

Armada runs modules **continuously**: you declare that a module should run on a
set of devices, and each device's agent keeps it alive — restarting it if it
exits — until you withdraw the declaration.

The platform is deliberately transparent: the agent only **observes and
reports** (inventory, health, metrics) and supervises **administrator-approved**
modules. It contains no persistence, stealth, credential harvesting, privilege
escalation, or defense-evasion behaviour by design.

---

## Components

| Binary          | Runs on          | Role                                                                 |
| --------------- | ---------------- | -------------------------------------------------------------------- |
| `armada-server` | your VPS         | Control plane. Stores fleet state, ingests agent telemetry.          |
| `armada-agent`  | each managed box | Enrolls, reports inventory + heartbeats, supervises deployed modules. |
| `armada-relay`  | optional         | Reverse proxy for hierarchical fleets; caches module downloads.       |

```
   operator (curl)                  VPS                        managed devices
  ┌────────────────┐        ┌──────────────────┐            ┌────────────────┐
  │  REST client   │──REST──▶│   armada-server  │◀──REST────│  armada-agent  │ × N
  └────────────────┘        │   (control plane)│            └────────────────┘
        ▲                    └──────────────────┘                   │
        │  operator token                        bearer API key ────┘
        └──────────────── you ────────────────────────────────────
```

Operators authenticate with a bearer operator token; each agent authenticates
with a per-device **API key** it receives once, at enrollment. There is **one
fleet** — no tenants, no tenant header.

---

## Architecture

Clean/hexagonal layering — dependencies point inward, transport and storage are
swappable adapters:

```
cmd/                    entrypoints (armada-server, armada-agent, armada-relay)
internal/
  domain/               entities + invariants (System, Deployment, Service…)
  service/              use cases (join, ingest, health, deployments) — the core
  store/                persistence ports (interfaces)
    memory/             in-memory adapter (default; used by tests) + snapshots
  httpapi/              REST transport adapter (server side)
  wire/                 custom binary protocol (agent heartbeat channel)
  tlsca/                internal CA: TLS/mTLS identities for both transports
  eventbus/             in-process push hub (SSE service wakes)
  dispatch/             cross-node wake bridge (NATS; -tags nats)
  relay/                reverse proxy + module cache for relay nodes
  agent/                agent run loop, supervisor, control-plane client
    proc/               supervised child-process handle (pid, output tail, stop)
    inventory/          read-only host inventory collector
  config/               env-driven configuration
migrations/             PostgreSQL schema
deploy/                 Dockerfile + docker-compose
```

`internal/service` knows nothing about HTTP or SQL. Swapping the in-memory store
for PostgreSQL, or adding a gRPC transport, touches only the adapter layer.
See [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) for the full report.

### Health model

Health is derived, not stored as ground truth: a system is `healthy` when it has
beaconed within 3 heartbeat intervals and self-reports OK, `degraded` when it
beacons but reports a problem, and `offline` once it misses that window. It is
recomputed at read time, so a box that stops beaconing shows `offline` even if
nothing wrote to it.

---

## Quick start

Requires Go 1.26+.

```bash
# 1. Build the binaries into ./bin
make build

# 2. Run the control plane. State is served from RAM; set ARMADA_STATE_FILE to
#    keep it across restarts/reboots (zero external deps either way).
ARMADA_OPERATOR_TOKEN=op-secret ARMADA_STATE_FILE=./armada-state.json ./bin/armada-server

# 3. In another shell, point your client at it
export SERVER=http://localhost:8080
export TOKEN=op-secret

# 4. Create a reusable join key
curl -sX POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"name":"fleet","region":"eu-west"}' $SERVER/api/v1/join-tokens

# 5. On each device/VM, run the one-liner — it self-installs and self-registers
wget -qO- 'http://<vps>:8080/manage?join=<key>' | sh

# 6. See the fleet
curl -s -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/systems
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
curl -sX POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"name":"fleet","region":"eu-west","tags":["iot"]}' \
     $SERVER/api/v1/join-tokens
```

The response contains the plaintext key (shown **once**). Run it on any device:

```bash
# Linux / macOS / BSD:
wget -qO- 'http://<vps>:8080/manage?join=<key>' | sh

# Windows (PowerShell, as Administrator):
iwr -useb 'http://<vps>:8080/manage/install.ps1?join=<key>' | iex
```

The installer detects the host (`uname -s` / `uname -m`, or
`$PROCESSOR_ARCHITECTURE` on Windows), downloads the matching agent, installs it
as a service (**systemd**, **OpenRC**, or a `nohup` fallback on Linux; a
**Scheduled Task** on Windows), and **auto-registers** the device. It picks up
the key's group presets (project/region/tags).

Devices are deduplicated by a stable machine id (`/etc/machine-id`,
Windows `MachineGuid`), so re-installs, reboots, and IP changes never create a
duplicate. Set `ARMADA_MACHINE_ID` to override it on cloned images/containers.

Manage keys with `GET`/`DELETE /api/v1/join-tokens[/{id}]`. Options on create:
`"approval":"manual"` (device lands `pending` until
`POST /api/v1/systems/{id}/approve`), `"max_uses":N`, and `"ttl_seconds"` if you
*do* want it to expire.

> **Dev note:** join keys are currently **not required**. An agent with no
> `ARMADA_JOIN_TOKEN` is enrolled openly, so any device that can reach the server
> joins. The control plane logs a loud `OPEN ENROLLMENT` warning at startup. This
> is a development convenience — the join-token machinery is intact, and
> requiring keys again is a one-line change in `httpapi.handleJoin` (reject an
> empty token). **Do not run open enrollment on a server exposed to untrusted
> networks.**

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

Agents need no certificate ceremony. At join, the agent generates a keypair,
sends only a CSR, and receives back a client certificate naming the system it
was assigned plus the CA to verify the control plane — both persisted in its
`0600` state file. The private key never leaves the device.

### What this buys you

| Property | How |
| -------- | --- |
| Nobody can read agent traffic | TLS 1.2+ on REST *and* the binary channel |
| Nobody can tamper with traffic in flight | TLS integrity |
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

| Env (agent) | Purpose |
| ----------- | ------- |
| `ARMADA_TLS_CA_CERT` | Trust anchor. Agents learn it at join, so this is normally unnecessary |
| `ARMADA_TLS_CLIENT_CERT` / `ARMADA_TLS_CLIENT_KEY` | Pre-issued client cert, for agents enrolled out of band |
| `ARMADA_TLS_INSECURE` | Skip verification — **development only** |

---

## Running work on devices (modules)

Beyond seeing devices, you can *act* on them by deploying **modules** — small
programs each agent supervises on the device. Two runtimes are supported, and the
control plane picks whichever the module was published as:

| Runtime  | Author in     | How it runs on the device                              |
| -------- | ------------- | ------------------------------------------------------ |
| `native` | C (gcc/clang) | cross-compiled per-arch binary, run directly (fastest) |
| `python` | Python        | the device's `python3` interpreter                     |

### A module is a daemon

Armada supervises modules; it does not fire-and-forget them:

- The agent starts your module and watches it.
- If it **exits — for any reason, including success** — that's reported as
  `crashed` and the agent restarts it with exponential backoff.
- It stops only when you remove its deployment: the agent sends `SIGTERM` (then
  kills it after a grace period) and reports `stopped`.

So a module **loops**. A one-shot script becomes a restart loop forever; if your
work is genuinely one-shot, do it at startup and then enter a supervision loop
(`modules/src/ftp.c` is written exactly that way).

```bash
cd modules && ./build-native.sh ftp src/ftp.c   # -> dist/ftp/<os>-<arch>

# What's publishable, and its runtime:
curl -s -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/modules

# Declare it should run everywhere (or filter: region/tag/project/arch/os):
curl -sX POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"module":"ftp"}' $SERVER/api/v1/deployments

# Per-device state + a running/crashed census:
curl -s -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/deployments/<id>

# Stop it everywhere:
curl -sX DELETE -H "Authorization: Bearer $TOKEN" $SERVER/api/v1/deployments/<id>
```

Under the hood: a **deployment** is desired state that fans out to one
**service** per matched device. Each agent reads its desired services (a pure
read — nothing is claimed), downloads the module (native fetches its own
`os/arch`), starts it, and reports what it observes: state, pid, restart count,
last exit code, and a bounded 8 KiB tail of its output. See
[`modules/README.md`](modules/README.md) for both build/publish flows.

> Modules run with the agent's privileges and are **not sandboxed** —
> allowlisting, approval gates, and sandboxing are deferred to production
> hardening.

---

## REST API

Operator endpoints require `Authorization: Bearer <operator-token>`:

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
| GET    | `/api/v1/modules`                     | list deployable modules        |
| POST   | `/api/v1/deployments`                 | declare a module to run on matched devices |
| GET    | `/api/v1/deployments` · `/{id}`       | list / detail + per-device services + census |
| DELETE | `/api/v1/deployments/{id}`            | withdraw; agents stop the processes |

`GET /api/v1/systems` filters on `project`, `region`, `environment`, `provider`,
repeatable `tag`, `arch`, `os`, `lifecycle`, `health`, `limit`, `offset`.
`POST /api/v1/deployments` takes `{"module":…, "args":[…]}` plus the same
selector fields.

### Operator CLI

`make cli` builds `bin/armada`, a stateless command-line wrapper over the
operator API above — nothing the CLI does is unavailable to `curl`. It reads its
connection settings from flags, then the environment, then `~/.armada`:

```sh
# ~/.armada  (KEY=VALUE; quote tokens with shell-special characters)
ARMADA_URL=https://control.example.com
ARMADA_TOKEN='op-secret'
```

```sh
armada systems region=eu-west health=healthy   # filtered device table
armada system <id>                              # device detail (JSON)
armada approve <id>                             # approve a manual-join device
armada modules                                  # deployable module catalog
armada deploy ftp region=eu-west tags=edge,prod # declare a continuous deployment
armada deployments                              # rollout status
armada rm <id>                                  # withdraw a deployment
armada join-token create name=fleet ttl_seconds=3600
```

`systems` and `modules` render as tables; everything else prints JSON. Add
`--json` to force raw JSON, `--url`/`--token` to override the connection, or
`--insecure` for a self-signed control plane in development. Run `armada help`
for the full command list.

Agent endpoints:

| Method | Path                              | Auth              | Purpose                    |
| ------ | --------------------------------- | ----------------- | -------------------------- |
| POST   | `/agent/v1/join`                  | join key (body)   | self-register → API key    |
| POST   | `/agent/v1/heartbeat`             | agent bearer key  | liveness + metrics         |
| POST   | `/agent/v1/inventory`             | agent bearer key  | upload inventory           |
| GET    | `/agent/v1/services`              | agent bearer key  | read desired services      |
| POST   | `/agent/v1/services/{id}/status`  | agent bearer key  | report observed state      |
| GET    | `/agent/v1/modules/{name}`        | agent bearer key  | download a module (native `?os=&arch=`, or python) |
| GET    | `/agent/v1/events`                | agent bearer key  | SSE wake stream            |
| POST   | `/agent/v1/peer`                  | agent bearer key  | advertise this device's peer relay |
| GET    | `/agent/v1/peers`                 | agent bearer key  | brokered peer relays to reach the control plane through |

Unauthenticated: `GET /healthz`, `GET /readyz`, `GET /manage...` (install).

### Security notes

- Join keys and agent API keys are stored only as SHA-256 hashes; plaintext is
  shown exactly once.
- Operator token and join keys are compared in constant time.
- Join keys are revocable, dedupe devices by stable machine id, and support
  optional expiry, use caps, and a manual-approval gate.
- Agents can only report for the system their key is bound to; a client-supplied
  `system_id` on heartbeat/inventory is ignored in favour of the authenticated
  identity, and a status report for another device's service is rejected.
- An agent's status report can never change a service's `desired` flag —
  observation cannot rewrite intent.
- P2P fallback keeps the control plane authoritative: peers are brokered by the
  control plane (never discovered), a relay forwards only to its own upstream
  (never an open proxy), and with an https control plane the peer tunnels
  ciphertext end-to-end and cannot read or inject. It bridges a partition; it is
  not an agent-to-agent command mesh.
- Both transports run over **TLS**, and agents authenticate with **mTLS** using a
  certificate issued at join. The certificate subject is bound to the system its
  API key resolves to, so a leaked key cannot be replayed from another machine.
  See [Encrypted transport](#encrypted-transport-tls--mtls).
- The scaffold's operator auth (static token) is the seam where full OAuth2/OIDC
  + RBAC plugs in without touching the service layer.

---

## Deployment

```bash
# Build a static, non-root server image and run it:
cd deploy
ARMADA_OPERATOR_TOKEN=change-me docker compose up --build
```

### Durable state + autostart on reboot

The control plane keeps fleet state (systems, join keys, agent identities,
deployments) in RAM for speed, but set `ARMADA_STATE_FILE` and it snapshots that
state to disk on an interval and on shutdown, reloading it on boot — so a restart
or reboot keeps the whole fleet, and every enrolled agent keeps authenticating.
Tune the flush cadence with `ARMADA_SNAPSHOT_INTERVAL` (default `5s`); a hard
crash loses at most that window, a clean restart loses nothing. What survives is
your **intent**: agents re-report their observed service state on their next push.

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

Dispatch is **push-based**: creating or removing a deployment wakes the target
agents immediately rather than waiting for their next poll. On a single
control-plane node that happens in-process, with zero dependencies, and needs no
configuration.

Scaling past one node introduces a gap: an agent holds its push connection to
exactly one node, but the deployment targeting it may be created on any node.
Point the fleet at NATS and every wake fans out to all nodes; whichever one holds
that agent's connection delivers it.

```bash
make server-nats                                   # build with the NATS adapter
ARMADA_NATS_URL=nats://nats.internal:4222 ./bin/armada-server
```

```
  operator ──▶ node A  (creates deployment, publishes wake)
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
desired state is still fetched over the authenticated API — so a duplicate or
lost wake costs at most one poll interval, never a lost deployment.

### P2P fallback (reach the control plane through a peer)

When an agent's own path to the control plane goes down but a fleet-mate's is
still up, the agent can tunnel its traffic through that peer to get through. This
is a resilience fallback, **not** a mesh: the control plane stays the sole
authority and a peer is only a dumb transport.

The guardrails are the whole point of the design:

- **Off by default.** Providing a relay needs `ARMADA_PEER_ADDR`; using one needs
  `ARMADA_PEER_FALLBACK=true`. They're independent opt-ins.
- **Control-plane-brokered, never discovered.** An agent learns candidate peers
  only from the control plane (`GET /agent/v1/peers`, which returns healthy,
  enrolled fleet-mates that advertised a relay). Agents do not scan, gossip, or
  find each other — the operator's control plane owns the topology.
- **A peer is a blind, single-destination pipe.** A relay forwards to exactly one
  place — its own upstream (the control plane, or the relay it uses) — and
  refuses every other target, so it can never be an open proxy. For an https
  control plane it tunnels via HTTP CONNECT, so the caller's TLS is end-to-end
  with the control plane: the peer carries only ciphertext and can neither read
  the traffic nor inject or alter a command.
- **No new authority.** A peer can only reach the one host it could already
  reach, and the control plane still authenticates the origin agent end-to-end.
  So a relay bridges a network partition without granting any access a caller
  lacked.
- **Fallback only.** The direct path is always tried first; a peer is used only
  when the direct connection fails, and the agent drops back to direct as soon
  as it recovers.

```bash
# On a well-connected device, offer a relay to fleet-mates:
ARMADA_PEER_ADDR=:9090 ARMADA_PEER_ADVERTISE=10.0.0.5:9090 ./bin/armada-agent

# On a device with flaky connectivity, use brokered peers as a fallback:
ARMADA_PEER_FALLBACK=true ./bin/armada-agent
```

This is deliberately *not* an autonomous agent-to-agent command mesh: peers never
issue each other commands, never discover each other, and never become an
alternative source of desired state. If you want a permanent operator-run
forwarding tier instead of a fallback, use `armada-relay`.

### Cross-compiling agents

The agent is pure Go and cross-compiles to the full architecture matrix
(x86/amd64, arm/arm64, riscv64, mips64le, ppc64le, s390x, …) across Linux,
Windows, macOS, and the BSDs:

```bash
make agents   # writes bin/agents/armada-agent-<os>-<arch>
```

---

## Configuration

| Env (server) | Purpose |
| ------------ | ------- |
| `ARMADA_ADDR` | Listen address (default `:8080`) |
| `ARMADA_OPERATOR_TOKEN` | Operator bearer token |
| `ARMADA_STATE_FILE` / `ARMADA_SNAPSHOT_INTERVAL` | Durable snapshot persistence |
| `ARMADA_AGENT_DIST_DIR` / `ARMADA_MODULE_DIR` | What `/manage` and modules are served from |
| `ARMADA_HEARTBEAT_INTERVAL` | Expected agent beacon period (drives health) |
| `ARMADA_WIRE_ADDR` | Enable the binary heartbeat listener |
| `ARMADA_JOIN_WEBHOOK` | Notify a webhook when a device joins |

| Env (agent) | Purpose |
| ----------- | ------- |
| `ARMADA_SERVER_URL` | Control-plane base URL |
| `ARMADA_JOIN_TOKEN` | Reusable join key (optional; see the dev note above) |
| `ARMADA_MACHINE_ID` | Override the auto-derived machine id (cloned images) |
| `ARMADA_AGENT_STATE` | Where the agent persists its identity (`0600`) |
| `ARMADA_PYTHON` | Override the Python interpreter for `.py` modules |
| `ARMADA_SERVICE_POLL_INTERVAL` | Desired-state poll fallback (default `30s`; SSE is primary) |
| `ARMADA_RESTART_BACKOFF_BASE` / `_MAX` | Supervisor restart backoff (default `5s` / `5m`) |
| `ARMADA_HEARTBEAT_INTERVAL` / `ARMADA_INVENTORY_INTERVAL` | Telemetry cadence |
| `ARMADA_PROCTITLE_CONFIG` | JSON map of os/arch → process name |
| `ARMADA_PEER_ADDR` / `ARMADA_PEER_ADVERTISE` | Offer a peer relay here / the address fleet-mates dial for it |
| `ARMADA_PEER_FALLBACK` | Use brokered peers to reach the control plane when the direct path is down (default off) |
| `ARMADA_PEER_REFRESH_INTERVAL` | How often to refresh the brokered peer list (default `60s`) |

---

## Build & test

```bash
make test     # unit + HTTP integration tests (in-memory, no external services)
make vet      # go vet (default and -tags nats)
make cover    # coverage summary
```

The test suite exercises the full flow — create join key → device joins →
heartbeat → health transition → offline detection — both at the service layer
and end-to-end through the real HTTP router, plus the continuous model
(fan-out, repeatable desired-state reads, observation vs intent, removal).

---

## Status & roadmap

Implemented and verified end-to-end today: control plane, management agent,
zero-touch join (reusable keys, auto-register, machine-id dedupe, approval gate),
heartbeat/health, **real per-platform metrics** (CPU/mem/disk/load/net/temp on
Linux, CPU/mem/disk on Windows), inventory, self-hosting one-command install
(`/manage`, auto OS/arch detection, systemd/OpenRC/Scheduled-Task),
`MANAGEMENT AGENT` process name, **continuous module supervision** (deployments
fan out to per-device services; agents keep native C binaries or Python scripts
running, restart them with backoff, and report state/pid/restarts/output),
**durable snapshot persistence** (RAM-speed store that survives
restarts/reboots via `ARMADA_STATE_FILE`), **encrypted transport** (TLS on both
REST and the binary channel, with mTLS client certificates issued to each agent
at join and bound to its system), **push-based dispatch** (in-process by default;
NATS for multi-node fan-out via `make server-nats`), **hierarchical relays**,
Docker packaging, and cross-compilation across the architecture matrix. The
default build has zero external dependencies (standard library only); NATS is the
single opt-in dependency, compiled in with `-tags nats`.

Designed-for and next up (adapter-layer work, no core changes):

- PostgreSQL store adapter (schema already in `migrations/`) + Redis cache
- gRPC transport alongside REST; Go/Python SDKs
- OAuth2/OIDC + RBAC operator auth; audit log
- Certificate rotation + revocation (CRL/OCSP) for long-lived fleets
- Prometheus metrics + OpenTelemetry tracing
- Module allowlisting, approval gates, and an execution sandbox
- Log streaming for supervised services (today only a bounded tail travels)
