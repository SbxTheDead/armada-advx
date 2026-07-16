# Armada — Architecture

A technical report on the structure of the platform: its components, layering,
data model, request flows, and the seams designed for future growth.

- **~10,600 lines of Go**, 21 packages, **one external dependency** (NATS, and
  only in the optional `-tags nats` build; the default build is standard-library
  only).
- Three binaries from one module: `armada-server`, `armada-agent`,
  `armada-relay`.
- **API-first:** there is no web UI and no CLI. The operator drives everything
  through the REST API.
- **Single fleet:** there is no tenant scoping. One control plane manages one
  fleet, and a valid operator token grants access to all of it.

---

## 1. Design principles

1. **Clean / hexagonal architecture.** Dependencies point inward. The domain and
   use-case layers know nothing about HTTP, SQL, or any external system.
   Transport and storage are swappable adapters behind interfaces (ports).
2. **Near-zero dependencies.** The default build is pure standard library. This
   keeps the agent tiny, cross-compilable to every architecture, and free of
   supply-chain surface. NATS is opt-in behind a build tag.
3. **Ports & adapters for everything I/O.** Persistence is a set of interfaces;
   the default adapter is in-memory, and a PostgreSQL adapter drops in behind the
   same interfaces without touching business logic.
4. **The agent only observes, reports, and supervises approved modules.** No
   persistence beyond its own identity file, no stealth, no privilege escalation.
5. **Desired state, not commands.** The control plane declares what *should* be
   running; agents reconcile toward it and report what *is*. See §5.

---

## 2. Component topology

```
   operator (curl/scripts)           VPS (control plane)                managed devices
  ┌────────────────┐          ┌───────────────────────────┐         ┌────────────────┐
  │  REST client   │──REST───▶│        armada-server      │◀──REST──│  armada-agent  │ × N
  │                │          │  ┌─────────────────────┐  │         │  MANAGEMENT    │
  └────────────────┘          │  │ httpapi (transport) │  │         │  AGENT         │
        ▲                     │  ├─────────────────────┤  │         └────────┬───────┘
        │ operator token      │  │ service (use cases) │  │                  │
        │                     │  ├─────────────────────┤  │   join key ▶ self-register
        │                     │  │ store (ports)       │  │   bearer key ▶ heartbeat,
        └──────── you ────────│  │  └ memory (adapter) │  │           inventory, services
                              │  └─────────────────────┘  │
                              │  serves: /manage installer│
                              │          + agent binaries  │
                              │          + modules         │
                              └───────────────────────────┘
```

- **`armada-server`** — the control plane. Holds fleet state, ingests telemetry,
  declares deployments, and self-hosts the agent installer + modules.
- **`armada-agent`** — runs on each device. Enrolls via a join key, then reports
  heartbeats + inventory and **supervises** its assigned modules, keeping them
  running. Presents as `MANAGEMENT AGENT` in htop.
- **`armada-relay`** — optional reverse proxy for hierarchical topologies: agents
  connect to a relay, which forwards upstream and caches module downloads.

---

## 3. Layered architecture

```
        ┌───────────────────────────────┐
        │  transport (adapters)         │
        │   httpapi (REST)   wire (bin) │
        └───────────────┬───────────────┘
                        │ depends on
        ┌───────────────▼───────────────┐
        │  service (use cases)          │   Fleet: join, telemetry, health,
        │   internal/service            │   deployments, service supervision state
        └───────────────┬───────────────┘
                        │ depends on
        ┌───────────────▼───────────────┐        ┌───────────────────────────┐
        │  domain (entities + rules)    │◀───────│  store (ports)            │
        │   internal/domain             │  uses  │   internal/store          │
        └───────────────────────────────┘        │    └ memory (adapter)     │
                                                 └───────────────────────────┘
```

**The dependency rule:** arrows point inward. `service` imports `domain` and the
`store` interfaces; it never imports `httpapi` or a concrete store. Swapping REST
for gRPC, or in-memory for PostgreSQL, touches only an adapter.

---

## 4. Package layout

| Package | Role |
| --- | --- |
| `cmd/armada-server` | server entrypoint; wiring + graceful shutdown |
| `cmd/armada-agent`  | agent entrypoint |
| `cmd/armada-relay`  | relay entrypoint (hierarchical topology) |
| `internal/domain`   | entities + invariants (`System`, `JoinToken`, `AgentIdentity`, `Heartbeat`, `Inventory`, `Deployment`, `Service`) and sentinel errors |
| `internal/service`  | use cases — `Fleet` (`fleet.go`) + deployments (`deploy.go`) |
| `internal/store`    | persistence **ports** (interfaces) |
| `internal/store/memory` | in-memory adapter (default; substrate for tests) + snapshot persistence |
| `internal/httpapi`  | REST transport: routing, middleware, handlers, `/manage` self-install, installer templates |
| `internal/wire`     | custom binary protocol for the agent heartbeat channel (framing only; TLS supplies security) |
| `internal/tlsca`    | internal CA — mints the TLS/mTLS identities both transports use |
| `internal/eventbus` | in-process push hub: SSE service wakes (default `Notifier`) |
| `internal/dispatch` | cross-node wake bridge over NATS (`-tags nats`); same `Notifier` port |
| `internal/relay`    | reverse-proxy + module cache for relay nodes |
| `internal/config`   | env-driven configuration for server + agent |
| `internal/agent`    | agent run loop, control-plane client, **supervisor**, machine-id, proc-title, metrics |
| `internal/agent/peer` | peer relay: a restricted, single-destination proxy for P2P fallback |
| `internal/agent/proc` | long-lived child process handle: pid, bounded output tail, graceful stop |
| `internal/agent/inventory` | read-only host inventory collector |
| `internal/agent/nativerun` | start native binary modules |
| `internal/agent/pyrun`     | start Python modules via the device interpreter |
| `internal/agent/ephemeral` | picks a RAM-backed dir for module artifacts |

---

## 5. Domain model

```
System 1───1 AgentIdentity              (bearer key hash → system)
   │
   ├──* Heartbeat (latest kept)          metrics + liveness
   ├──1 Inventory (snapshot)             hardware/OS/NICs
   └──* Service ─── belongs to ─── Deployment

JoinToken (reusable) ──issues──▶ System (auto-created on join)
```

Key types (`internal/domain`):

- **`System`** — a managed device. Carries identity (`ID`, `MachineID`, `FQDN`),
  grouping dimensions (`Project`, `Region`, `Environment`, `Provider`, `Tags`,
  `Labels`), reported facts (`Arch`, `OS`, `AgentVersion`), and derived state
  (`Lifecycle`, `Health`, `LastCheckIn`).
- **`JoinToken`** — reusable bootstrap key (hash only stored) with grouping
  presets, `ApprovalPolicy` (auto/manual), optional `MaxUses`/`ExpiresAt`,
  revocation.
- **`AgentIdentity`** — per-device bearer credential (hash only).
- **`DeviceFacts`** — what a joining agent self-reports.
- **`Heartbeat` + `Metrics`** — periodic liveness beacon (CPU/mem/disk/load/net/temp).
- **`Inventory`** (+ `OSInfo`, `CPUInfo`, `DiskInfo`, `NetInterface`) — detailed snapshot.
- **`Deployment` + `Service`** — see below.

### Continuous execution: deployments and services

Armada runs **long-lived daemons**, not one-shot jobs. There is no queue and
nothing to claim.

- A **`Deployment`** is an operator declaration of desired state: *module M must
  run continuously on every device matching this selector*. It fans out into one
  `Service` per matched device and stays in force until it is **removed** — it
  never "completes". `Deployment.Active()` is simply `RemovedAt == nil`.
- A **`Service`** is one device's supervised instance of that module. It has two
  halves with two different owners, and the split is the crux of the design:
  - **`Desired`** is the control plane's *intent*. Only an operator changes it
    (it flips to `false` when the deployment is removed).
  - **`State`, `PID`, `Restarts`, `LastExitCode`, `OutputTail`, `StartedAt`** are
    the agent's *observation*, refreshed by periodic status reports. A status
    report can never alter `Desired`.

`ServiceState` has no success terminal — an exit is an event, not a completion:

```
pending ──agent starts it──▶ running ──process exits──▶ crashed
                               ▲                           │
                               └────restart (backoff)──────┘

any state ──operator removes the deployment──▶ stopped
```

`stopped` is the only resting end state. `SummarizeDeployment` reports a
deployment as a census of its instances (running/crashed/pending/stopped) rather
than a single status, because a continuous deployment has no single status.

Health is **derived at read time**, not stored as truth: `EvaluateHealth` marks a
device offline once it misses 3 heartbeat intervals, so a device that stops
beaconing reads offline even if nothing writes to it.

---

## 6. Persistence (ports & adapters)

`internal/store` defines five ports:

| Port | Responsibility |
| --- | --- |
| `SystemStore`    | systems; incl. `GetByFQDN`, `GetByMachineID` (dedupe) |
| `JoinTokenStore` | reusable join keys |
| `IdentityStore`  | agent bearer credentials; `GetByAPIKeyHash` for auth |
| `TelemetryStore` | latest heartbeat + inventory per system |
| `DeployStore`    | deployments + services; `ListForSystem` (an agent's desired state) |

`DeployStore` has no claim operation, deliberately. A service is standing intent,
not a work item handed out once, so `ListForSystem` is a **pure read**: an agent
can ask as often as it likes and always gets the same answer. `ListForSystem`
returns what the device must keep running *plus* what it must still wind down
(un-desired but not yet confirmed stopped), and drops a service entirely once the
agent has reported it stopped — at that point there is nothing left to act on.

`internal/store/memory` implements all five over one mutex-guarded core, exposed
as per-port adapter structs (one type cannot implement `Create` for two ports).
It is the default backend and the substrate for every unit test — deterministic,
no external services.

**PostgreSQL** is designed for but not yet wired: `migrations/0001_init.sql`,
`0002_join_tokens.sql`, and `0003_deployments.sql` define the schema (systems,
join_tokens, agent_identities, heartbeats, inventory_snapshots, deployments,
services, with GIN indexes on tags/labels). Wiring it is a pure adapter addition.

> **Durability:** the in-memory store is snapshot-persisted when
> `ARMADA_STATE_FILE` is set — the working set stays in RAM, but the whole store
> is flushed to a single JSON file on an interval and on shutdown, and reloaded
> on boot (`internal/store/memory/persist.go`), the way Redis RDB snapshots
> work. Writes are atomic (temp file + rename); the credential hashes the domain
> types omit from JSON are serialized explicitly so join keys and agent auth
> survive a reload. What matters across a restart is the operator's **intent**:
> the agents re-report their observed service state on their next status push.
> A hard crash loses at most one snapshot interval; a clean restart loses nothing.

---

## 7. Transport / API surface

All operator routes require `Authorization: Bearer <operator-token>`. There is no
tenant header: one control plane serves one fleet. Agent routes require the device
bearer key, except `join` (the key in the body authorizes) and `/manage`
(unauthenticated installer).

When TLS is configured every route is served over it, and with
`ARMADA_TLS_REQUIRE_CLIENT_CERT` the authenticated agent routes additionally
require a client certificate whose subject matches the system the bearer key
resolves to. The listener uses `VerifyClientCertIfGiven` rather than
`RequireAndVerifyClientCert`, because `join`, `/manage`, and `/healthz` must stay
reachable by devices that do not have a certificate yet (and by plain `wget`);
the requirement is therefore enforced per-route in middleware, once the peer
chain is known, instead of at the listener.

**Operator API**

| Method | Path | Purpose |
| --- | --- | --- |
| GET  | `/api/v1/systems` `…/{id}` `…/{id}/inventory` `…/{id}/metrics` | list / detail / inventory / metrics |
| POST | `/api/v1/systems/{id}/approve` | approve a manual-join device |
| POST/GET/DELETE | `/api/v1/join-tokens[/{id}]` | manage reusable join keys |
| GET  | `/api/v1/modules` | list deployable modules + runtimes |
| POST | `/api/v1/deployments` | declare a module to run on a filtered set of devices |
| GET  | `/api/v1/deployments[/{id}]` | list / detail + per-device services and a state census |
| DELETE | `/api/v1/deployments/{id}` | withdraw desired state; agents stop the processes |

**Agent API**

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| POST | `/agent/v1/join` | join key (body) | self-register → bearer key |
| POST | `/agent/v1/heartbeat` · `/inventory` | bearer | telemetry |
| GET  | `/agent/v1/services` | bearer | read desired services (pure read) |
| POST | `/agent/v1/services/{id}/status` | bearer | report observed state |
| GET  | `/agent/v1/modules/{name}` | bearer | download module (native `?os=&arch=`, or python) |
| GET  | `/agent/v1/events` | bearer | SSE wake stream |
| POST | `/agent/v1/peer` | bearer | advertise this device's peer relay |
| GET  | `/agent/v1/peers` | bearer | brokered peer relays for P2P fallback |

**Self-hosting install** (unauth): `GET /manage`, `/manage/install.ps1`,
`/manage/bin/{os}/{arch}`, `/manage/{arch-alias}`. **Health:** `/healthz`, `/readyz`.

Middleware chain (outermost first): panic recovery → structured request logging →
auth → routes.

---

## 8. Core flows

### Zero-touch join (onboarding)

```
operator: POST /api/v1/join-tokens         ──▶ key shown once
device:   wget .../manage?join=KEY | sh    ──▶ installer detects os/arch, downloads agent,
                                               installs service, sets ARMADA_JOIN_TOKEN
agent:    POST /agent/v1/join {key, facts} ──▶ find-or-create System by machine-id,
                                               apply key presets, mint bearer key
agent:    POST /agent/v1/heartbeat (bearer)──▶ System → healthy
```

A join key is currently **optional**: a device that presents none is enrolled
openly (the server logs a loud warning at boot). Dedupe is by stable `MachineID`
(`/etc/machine-id`, Windows `MachineGuid`), so re-installs/reboots/IP changes
never create duplicates.

### Continuous supervision (the service channel)

```
operator: POST /api/v1/deployments {module, selector}
service:  Deploy → resolve runtime, create Deployment, one Service per matched
                   device (desired=true, state=pending), wake each device
agent:    SSE wake (or poll tick) ──▶ GET /agent/v1/services   (pure read)
agent:    reconcile: start supervision for newly desired, stop for un-desired
agent:    GET /agent/v1/modules/ftp?os=linux&arch=arm64   (native: its own arch)
agent:    start module as a child process; report state=running (+pid, startedAt)
          ├─ process exits    ──▶ report state=crashed (+exit code, output tail),
          │                        back off exponentially, restart, repeat
          └─ deployment removed ──▶ SIGTERM (kill after grace), report state=stopped
operator: GET /api/v1/deployments/{id}  ──▶ per-device state + running/crashed census
```

The agent owns one goroutine per service. Reconciliation is idempotent, so a
duplicated or spurious wake costs nothing: it re-reads the same desired state and
finds nothing to do. The poll ticker is the backstop when push is unavailable.

On shutdown the agent stops every supervised module rather than orphaning it —
the modules are its children.

### P2P fallback (reach the control plane through a peer)

When an agent's direct path to the control plane fails, it can tunnel through a
fleet-mate that is still connected. The design is constrained so it is a
resilience fallback and nothing more — specifically, not an autonomous
agent-to-agent command mesh, which Armada does not implement.

```
agent B --X--> control plane            (B's direct path is down)
   │
   │ 1. while healthy, B fetched peers:  GET /agent/v1/peers -> [A]  (brokered)
   │ 2. B's request fails at the transport layer -> retry through A
   ▼
agent A (peer relay) ──CONNECT──▶ control plane   (A only allows its own upstream)
   inner TLS is end-to-end B<->control plane; A carries ciphertext only
```

Four properties do the load-bearing work:

1. **Brokered, not discovered.** Peers come only from `GET /agent/v1/peers`, which
   `service.ListPeers` fills with healthy, enrolled fleet-mates that advertised a
   relay (`POST /agent/v1/peer` → `System.PeerAddr`). No scanning or gossip; the
   control plane owns the topology. An agent refreshes the list while it can
   still reach the control plane, so it is cached before a partition hits.
2. **Single-destination relay.** `internal/agent/peer` forwards to exactly one
   authority — the relay's own upstream — and 403s everything else, so it is
   never an open proxy. It grants no access the caller lacked: it can only reach
   the one host it could already reach.
3. **Blind tunnel.** For an https control plane the relay tunnels via HTTP
   CONNECT, so the origin's TLS is end-to-end with the control plane. The peer
   sees ciphertext; it cannot read the traffic, impersonate the control plane, or
   inject/alter a command. The control plane still authenticates the origin.
4. **Fallback only, opt-in both ways.** The direct path is always tried first
   (`Client.send`); a peer is used only on a transport failure, and only when
   `ARMADA_PEER_FALLBACK` is set. Offering a relay is the separate
   `ARMADA_PEER_ADDR` opt-in. Both default off.

The operator-run `armada-relay` remains the choice for a *permanent* forwarding
tier; P2P is the transient, brokered fallback.

### Self-hosting install distribution

The server cross-compiles/holds the agent for every arch and serves a smart
installer that detects the host and installs the right binary as a service
(systemd / OpenRC / nohup on Linux; Scheduled Task on Windows). This is the same
multi-arch-binary + `uname -m` distribution pattern the native module runtime uses.

---

## 9. Module runtimes

A module is a **daemon** supervised on devices. The runtime is chosen from what's
published in the server's module dir; the agent dispatches by `Service.Runtime`.

| Runtime | Published as | Executor | Notes |
| --- | --- | --- | --- |
| `native` | `<name>/<os>-<arch>` binaries | `agent/nativerun` | C cross-compiled per arch; primary C path; full native access |
| `python` | `<name>.py` | `agent/pyrun` | runs on device `python3`/`py`; interpreter discovery skips the Windows Store stub |

Both runners write the artifact to an ephemeral (RAM-backed where possible)
location, launch it, and hand back an `agent/proc.Process` — a live handle with
the pid, a bounded 8 KiB output tail, a channel that closes on exit, and a
graceful `Stop`. The tail is bounded on purpose: a module that logs forever must
not grow the agent's memory without bound.

A module that exits immediately is simply a service that crashes and is
restarted with backoff — under this model that is the expected treatment, not a
special case.

`modules/build-native.sh` cross-compiles a C source to static per-arch binaries;
`modules/src/ftp.c` is the example. Modules run with the agent's privileges and
are **not sandboxed**.

---

## 10. Security model

Implemented:
- Join keys + agent API keys stored only as **SHA-256 hashes**; plaintext shown once.
- Operator token & join keys compared in **constant time**.
- Join keys are revocable with optional expiry / use caps / manual-approval gate.
- Agents can only act on **their own** system: the server forces the authenticated
  identity onto heartbeat/inventory, and a status report for another device's
  service is rejected as not-found.
- An agent's status report can never change `Desired` — observation cannot
  rewrite intent.
- **P2P fallback is a brokered blind tunnel, not a mesh** (see §8): peers come
  only from the control plane, a relay forwards only to its own upstream (never
  an open proxy), the tunnel carries end-to-end-TLS ciphertext, and peers never
  command each other or become a source of desired state. Off by default.
- Path-traversal guards on module/binary names; request body size caps.
- **TLS on both transports** (REST and the binary `wire` channel), TLS 1.2 floor,
  from an internal CA (`internal/tlsca`) provisioned on first boot.
- **mTLS agent authentication**: at join the device generates a keypair and sends
  a CSR; the control plane signs it into a client certificate naming the system
  *it* assigned (the CSR's own subject is discarded, so a device cannot name
  itself into another identity). Authenticated agent routes then require both the
  bearer key **and** a certificate whose subject matches the system that key
  resolves to — a leaked key alone is not replayable, because the matching
  private key never leaves the device.

A note on the binary protocol: `internal/wire` is a wire *format*, not a security
mechanism. Framing bytes compactly hides nothing from an attacker. Confidentiality,
integrity, and peer authentication come from running that framing over TLS —
which is why the wire listener is a `tls.Listener` and enforces the same
certificate/identity binding as the REST middleware, rather than carrying any
bespoke cryptography of its own.

Deferred (documented, for production hardening):
- OAuth2/OIDC + RBAC operator auth (the current static token is the seam).
- Certificate rotation and revocation (CRL/OCSP) for long-lived fleets.
- Module allowlist + execution sandbox + approval gate.
- Requiring join keys again: restore the empty-token rejection in
  `httpapi.handleJoin` — a one-line change, not a rebuild.

---

## 11. Configuration (env-driven, twelve-factor)

**Server:** `ARMADA_ADDR`, `ARMADA_OPERATOR_TOKEN`, `ARMADA_HEARTBEAT_INTERVAL`,
`ARMADA_READ_TIMEOUT`, `ARMADA_WRITE_TIMEOUT`, `ARMADA_DATABASE_URL` (reserved),
`ARMADA_AGENT_DIST_DIR`, `ARMADA_MODULE_DIR`, `ARMADA_STATE_FILE`,
`ARMADA_SNAPSHOT_INTERVAL`, `ARMADA_WIRE_ADDR`, `ARMADA_JOIN_WEBHOOK`.
*Transport security:* `ARMADA_TLS_DIR`, `ARMADA_TLS_HOSTS`,
`ARMADA_TLS_REQUIRE_CLIENT_CERT`, `ARMADA_TLS_CERT`, `ARMADA_TLS_KEY`,
`ARMADA_TLS_CA_CERT`, `ARMADA_TLS_CA_KEY`, `ARMADA_TLS_CA_TTL`,
`ARMADA_TLS_CERT_TTL`. *Dispatch:* `ARMADA_NATS_URL`,
`ARMADA_NATS_SUBJECT_PREFIX` (both require `-tags nats`).

**Agent:** `ARMADA_SERVER_URL`, `ARMADA_JOIN_TOKEN`, `ARMADA_MACHINE_ID`,
`ARMADA_FQDN`, `ARMADA_API_KEY`, `ARMADA_AGENT_STATE`, `ARMADA_PYTHON`,
`ARMADA_WIRE_ADDR`, `ARMADA_PROCTITLE_CONFIG`, `ARMADA_HEARTBEAT_INTERVAL`,
`ARMADA_INVENTORY_INTERVAL`, `ARMADA_SERVICE_POLL_INTERVAL`,
`ARMADA_RESTART_BACKOFF_BASE`, `ARMADA_RESTART_BACKOFF_MAX`.
*Transport security:* `ARMADA_TLS_CA_CERT`, `ARMADA_TLS_CLIENT_CERT`,
`ARMADA_TLS_CLIENT_KEY`, `ARMADA_TLS_INSECURE` — normally unnecessary, since the
agent learns the CA and receives its client certificate at join.

**Relay:** `ARMADA_RELAY_ADDR`, `ARMADA_RELAY_UPSTREAM`, `ARMADA_RELAY_CACHE`,
`ARMADA_RELAY_TIMEOUT`.

---

## 12. Build, deploy, cross-compile

- `make build` (three binaries), `make agents` (cross-compile the agent to the
  full arch matrix into `bin/agents/`), `make test`, `make vet`, `make cover`.
- `make server-nats` builds the control plane with multi-node NATS dispatch.
- `deploy/Dockerfile` — static, non-root server image that also bakes in the
  cross-compiled agents for `/manage`.
- The agent is pure Go and cross-compiles to linux/darwin/windows/BSD across
  amd64/arm64/arm/386/riscv64/ppc64le/s390x/mips64le/loong64.

---

## 13. Testing

Unit + integration tests over the in-memory store (no external services):
- `service/fleet_test.go`, `service/join_test.go`, `service/openjoin_test.go` —
  join lifecycle, auto-register idempotency (machine-id dedupe), approval gate,
  max-uses/expiry/revoke, keyless enrollment, heartbeat→health→offline.
- `service/deploy_test.go` — the continuous model: fan-out per matching device,
  desired-state reads being repeatable (nothing is claimed), observation not
  overwriting intent, cross-device report rejection, removal winding services
  down, idempotent removal.
- `httpapi/server_test.go`, `httpapi/mtls_test.go` — full HTTP flow and mTLS
  identity binding.
- `store/memory/persist_test.go` — snapshot round-trip incl. credential hashes
  and surviving intent.
- `agent/pyrun/pyrun_test.go` — module start, exit codes, and stopping a
  long-running daemon.
- `wire/`, `tlsca/`, `eventbus/`, `dispatch/` — protocol, CA, push, and broker
  bridge.

---

## 14. Known gaps & roadmap

- **Persistence:** durable snapshot persistence lands via `ARMADA_STATE_FILE`
  (RAM-speed store that survives restart/reboot). Wiring the PostgreSQL adapter
  (schema ready, now incl. deployments/services) is the next step for multi-node
  scale.
- **Real metrics:** the agent collects real host metrics per platform —
  CPU/mem/disk/load/net/temp on Linux (procfs/sysfs/statfs), CPU/mem/disk on
  Windows (kernel32), graceful zeros elsewhere (`internal/agent/metrics*.go`).
- **Then:** PostgreSQL adapter; gRPC + SDKs; OAuth2/OIDC + RBAC; module
  allowlist + sandbox; Prometheus/OTel; file transfer; log streaming for
  supervised services (today only a bounded output tail travels with status).
