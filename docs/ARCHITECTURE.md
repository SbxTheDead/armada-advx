# Armada — Architecture

A technical report on the structure of the platform: its components, layering,
data model, request flows, and the seams designed for future growth.

- **~5,400 lines of Go**, 14 packages, **zero external dependencies** (standard
  library only).
- Three binaries from one module: `armada-server`, `armada` (CLI), `armada-agent`.
- CLI-first: there is no web UI; the operator drives everything from the terminal.

---

## 1. Design principles

1. **Clean / hexagonal architecture.** Dependencies point inward. The domain and
   use-case layers know nothing about HTTP, SQL, or any external system.
   Transport and storage are swappable adapters behind interfaces (ports).
2. **Zero dependencies.** The whole platform builds on the Go standard library.
   This keeps the agent tiny, cross-compilable to every architecture, and free of
   supply-chain surface.
3. **Ports & adapters for everything I/O.** Persistence is a set of interfaces;
   the default adapter is in-memory, and a PostgreSQL adapter drops in behind the
   same interfaces without touching business logic.
4. **The agent only observes, reports, and runs approved work.** No persistence
   beyond its own identity file, no stealth, no privilege escalation.
5. **Authorization is the boundary.** Devices join only with a valid reusable key;
   operators authenticate with a token scoped to a tenant.

---

## 2. Component topology

```
   operator terminal                 VPS (control plane)                managed devices
  ┌────────────────┐          ┌───────────────────────────┐         ┌────────────────┐
  │  armada  (CLI) │──REST───▶│        armada-server       │◀──REST──│  armada-agent  │ × N
  │  (opclient)    │          │  ┌─────────────────────┐  │         │  MANAGEMENT     │
  └────────────────┘          │  │ httpapi (transport) │  │         │  AGENT          │
        ▲                     │  ├─────────────────────┤  │         └────────┬───────┘
        │ operator token      │  │ service (use cases) │  │                  │
        │ + X-Tenant-ID       │  ├─────────────────────┤  │   join key ▶ self-register
        │                     │  │ store (ports)       │  │   bearer key ▶ heartbeat,
        └──────── you ────────│  │  └ memory (adapter) │  │              inventory, tasks
                              │  └─────────────────────┘  │
                              │  serves: /manage installer│
                              │          + agent binaries │
                              │          + modules        │
                              └───────────────────────────┘
```

- **`armada-server`** — the control plane. Holds fleet state, ingests telemetry,
  dispatches module runs, and self-hosts the agent installer + modules.
- **`armada`** — the operator CLI, a thin client of the REST API (`internal/opclient`).
- **`armada-agent`** — runs on each device. Enrolls via a join key, then reports
  heartbeats + inventory and executes tasks. Presents as `MANAGEMENT AGENT` in htop.

Both the CLI and the agents speak the **same REST API**; they differ only in which
routes they call and how they authenticate.

---

## 3. Layered architecture

```
        ┌───────────────────────────────────────────────┐
        │  transport (adapters)                          │
        │   httpapi (server REST)   opclient (CLI client)│
        └───────────────┬───────────────────────────────┘
                        │ depends on
        ┌───────────────▼───────────────┐
        │  service (use cases)           │   Fleet: register-free join, telemetry,
        │   internal/service             │   health, module dispatch, task lifecycle
        └───────────────┬───────────────┘
                        │ depends on
        ┌───────────────▼───────────────┐        ┌───────────────────────────┐
        │  domain (entities + rules)     │◀───────│  store (ports)            │
        │   internal/domain              │  uses  │   internal/store          │
        └───────────────────────────────┘        │    └ memory (adapter)     │
                                                  └───────────────────────────┘
```

**The dependency rule:** arrows point inward. `service` imports `domain` and the
`store` interfaces; it never imports `httpapi`, `opclient`, or a concrete store.
Swapping REST for gRPC, or in-memory for PostgreSQL, touches only an adapter.

---

## 4. Package layout

| Package | Role |
| --- | --- |
| `cmd/armada-server` | server entrypoint; wiring + graceful shutdown |
| `cmd/armada-agent`  | agent entrypoint |
| `cmd/armada`        | operator CLI (dispatch, formatting, live monitor) |
| `internal/domain`   | entities + invariants (`System`, `JoinToken`, `AgentIdentity`, `Heartbeat`, `Inventory`, `Job`, `Task`) and sentinel errors |
| `internal/service`  | use cases — `Fleet` (`fleet.go`) + module dispatch (`dispatch.go`) |
| `internal/store`    | persistence **ports** (interfaces) |
| `internal/store/memory` | in-memory adapter (default; substrate for tests) |
| `internal/httpapi`  | REST transport: routing, middleware, handlers, `/manage` self-install, installer templates |
| `internal/wire`     | custom binary protocol for the agent heartbeat channel (framing only; TLS supplies security) |
| `internal/tlsca`    | internal CA — mints the TLS/mTLS identities both transports use |
| `internal/eventbus` | in-process push hub: SSE task wakes (default `Notifier`) |
| `internal/dispatch` | cross-node wake bridge over NATS (`-tags nats`); same `Notifier` port |
| `internal/signing`  | Ed25519 module signing / verification |
| `internal/opclient` | operator REST client used by the CLI |
| `internal/config`   | env-driven configuration for server + agent |
| `internal/agent`    | agent run loop, control-plane client, machine-id, proc-title |
| `internal/agent/inventory` | read-only host inventory collector |
| `internal/agent/nativerun` | execute native binary modules |
| `internal/agent/pyrun`     | execute Python modules via the device interpreter |

---

## 5. Domain model

```
Tenant 1───* System 1───1 AgentIdentity        (bearer key hash → system)
                │
                ├──* Heartbeat (latest kept)    metrics + liveness
                ├──1 Inventory (snapshot)       hardware/OS/NICs
                └──* Task ─── belongs to ─── Job

JoinToken (reusable, tenant-scoped) ──issues──▶ System (auto-created on join)
```

Key types (`internal/domain`):

- **`System`** — a managed device. Carries identity (`ID`, `MachineID`, `FQDN`),
  grouping dimensions (`Project`, `Region`, `Environment`, `Provider`, `Tags`,
  `Labels`), reported facts (`Arch`, `OS`, `AgentVersion`), and derived state
  (`Lifecycle`, `Health`, `LastCheckIn`). Enums: `Lifecycle`
  (pending/enrolled/quarantine/retired), `Health` (unknown/healthy/degraded/offline).
- **`JoinToken`** — reusable bootstrap key (hash only stored) with grouping presets,
  `ApprovalPolicy` (auto/manual), optional `MaxUses`/`ExpiresAt`, revocation.
- **`AgentIdentity`** — per-device bearer credential (hash only).
- **`DeviceFacts`** — what a joining agent self-reports (machine-id, hostname,
  fqdn, os, arch).
- **`Heartbeat` + `Metrics`** — periodic liveness beacon (CPU/mem/disk/load/net/temp).
- **`Inventory`** (+ `OSInfo`, `CPUInfo`, `DiskInfo`, `NetInterface`) — detailed snapshot.
- **`Job` + `Task`** — a module run fanned out to one `Task` per device.
  `Runtime` (native/python), `TaskStatus` (pending/dispatched/succeeded/failed).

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
| `WorkStore`      | jobs + tasks; `ClaimPendingForSystem` (atomic pending→dispatched) |

`internal/store/memory` implements all five over one mutex-guarded core, exposed
as per-port adapter structs (one type cannot implement `Create` for two ports).
It is the default backend and the substrate for every unit test — deterministic,
no external services.

**PostgreSQL** is designed for but not yet wired: `migrations/0001_init.sql` and
`0002_join_tokens.sql` define the schema (tenants, systems, join_tokens,
agent_identities, heartbeats, inventory_snapshots, with per-tenant indexes and
GIN indexes on tags/labels). Wiring it is a pure adapter addition.

> **Durability:** the in-memory store is snapshot-persisted when
> `ARMADA_STATE_FILE` is set — the working set stays in RAM, but the whole store
> is flushed to a single JSON file on an interval and on shutdown, and reloaded
> on boot (`internal/store/memory/persist.go`), the way Redis RDB snapshots
> work. Writes are atomic (temp file + rename); the credential hashes the domain
> types omit from JSON are serialized explicitly so join keys and agent auth
> survive a reload. A hard crash loses at most one snapshot interval; a clean
> restart loses nothing. PostgreSQL remains the next step for multi-node.

---

## 7. Transport / API surface

All operator routes require `Authorization: Bearer <operator-token>` +
`X-Tenant-ID`. Agent routes require the device bearer key, except `join` (the key
in the body authorizes) and `/manage` (unauthenticated installer).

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
| GET  | `/api/v1/modules` | list dispatchable modules + runtimes |
| POST | `/api/v1/jobs` | run a module on a filtered set of devices |
| GET  | `/api/v1/jobs[/{id}]` | job list / detail + per-device results |

**Agent API**

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| POST | `/agent/v1/join` | join key (body) | self-register → bearer key |
| POST | `/agent/v1/heartbeat` · `/inventory` | bearer | telemetry |
| GET  | `/agent/v1/tasks` | bearer | claim pending tasks |
| POST | `/agent/v1/tasks/{id}/result` | bearer | report result |
| GET  | `/agent/v1/modules/{name}` | bearer | download module (native `?os=&arch=`, or python) |

**Self-hosting install** (unauth): `GET /manage`, `/manage/install.ps1`,
`/manage/bin/{os}/{arch}`, `/manage/{arch-alias}`. **Health:** `/healthz`, `/readyz`.

Middleware chain (outermost first): panic recovery → structured request logging →
auth → routes.

---

## 8. Core flows

### Zero-touch join (onboarding)

```
operator: armada join-token create        ──▶ POST /api/v1/join-tokens  (key shown once)
device:   wget .../manage?join=KEY | sh    ──▶ installer detects os/arch, downloads agent,
                                               installs service, sets ARMADA_JOIN_TOKEN
agent:    POST /agent/v1/join {key, facts} ──▶ find-or-create System by machine-id,
                                               apply key presets, mint bearer key
agent:    POST /agent/v1/heartbeat (bearer)──▶ System → healthy
```

Dedupe is by stable `MachineID` (`/etc/machine-id`, Windows `MachineGuid`), so
re-installs/reboots/IP changes never create duplicates.

### Module execution (task channel)

```
operator: armada run ftp --region eu   ──▶ POST /api/v1/jobs {module, filter}
service:  RunModule → resolve runtime, create Job, one Task per matched device (pending)
agent:    GET /agent/v1/tasks (poll)   ──▶ ClaimPendingForSystem (pending → dispatched)
agent:    GET /agent/v1/modules/ftp?os=linux&arch=arm64   (native: its own arch)
agent:    run module (nativerun / pyrun), capture exit + output
agent:    POST /agent/v1/tasks/{id}/result   ──▶ Task → succeeded/failed
operator: armada jobs watch <id>       ──▶ per-device results
```

### Self-hosting install distribution

The server cross-compiles/holds the agent for every arch and serves a smart
installer that detects the host and installs the right binary as a service
(systemd / OpenRC / nohup on Linux; Scheduled Task on Windows). This is the same
multi-arch-binary + `uname -m` distribution pattern the native module runtime uses.

---

## 9. Module runtimes

A module is a unit of work run on devices. The runtime is chosen from what's
published in the server's module dir; the agent dispatches by `Task.Runtime`.

| Runtime | Published as | Executor | Notes |
| --- | --- | --- | --- |
| `native` | `<name>/<os>-<arch>` binaries | `agent/nativerun` | C cross-compiled per arch; primary C path; full native access |
| `python` | `<name>.py` | `agent/pyrun` | runs on device `python3`/`py`; interpreter discovery skips the Windows Store stub |

`modules/build-native.sh` cross-compiles a C source to static per-arch binaries;
`modules/src/ftp.c` is the example. Modules run with the agent's privileges and
are **not sandboxed** — signing/allowlist/approval are deferred to production.

---

## 10. Security model

Implemented:
- Join keys + agent API keys stored only as **SHA-256 hashes**; plaintext shown once.
- Operator token & join keys compared in **constant time**.
- Join keys are revocable with optional expiry / use caps / manual-approval gate.
- Agents can only act on **their own** system (server forces the authenticated
  identity onto heartbeat/inventory/task-result; a device can't post another's).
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
- **Ed25519 module signing**: agents with `ARMADA_MODULE_PUBKEYS` refuse modules
  that are unsigned or tampered, so a compromised control plane or relay cannot
  push arbitrary code.

A note on the binary protocol: `internal/wire` is a wire *format*, not a security
mechanism. Framing bytes compactly hides nothing from an attacker. Confidentiality,
integrity, and peer authentication come from running that framing over TLS —
which is why the wire listener is a `tls.Listener` and enforces the same
certificate/identity binding as the REST middleware, rather than carrying any
bespoke cryptography of its own.

Deferred (documented, for production hardening):
- OAuth2/OIDC + RBAC operator auth (current static-token + `X-Tenant-ID` is the seam).
- Certificate rotation and revocation (CRL/OCSP) for long-lived fleets.
- Module allowlist + execution sandbox + approval gate for `run` (signing is done).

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
`ARMADA_WIRE_ADDR`, `ARMADA_PROCTITLE_CONFIG`, `ARMADA_MODULE_PUBKEYS`,
`ARMADA_HEARTBEAT_INTERVAL`, `ARMADA_INVENTORY_INTERVAL`, `ARMADA_TASK_POLL_INTERVAL`.
*Transport security:* `ARMADA_TLS_CA_CERT`, `ARMADA_TLS_CLIENT_CERT`,
`ARMADA_TLS_CLIENT_KEY`, `ARMADA_TLS_INSECURE` — normally unnecessary, since the
agent learns the CA and receives its client certificate at join.

**CLI:** `ARMADA_SERVER_URL`, `ARMADA_OPERATOR_TOKEN`, `ARMADA_TENANT_ID`
(overridable per command with `--server/--token/--tenant`), plus
`ARMADA_TLS_CA_CERT`, `ARMADA_TLS_CLIENT_CERT`, `ARMADA_TLS_CLIENT_KEY`,
`ARMADA_TLS_INSECURE` (`--ca-cert/--client-cert/--client-key/--insecure`). The
CLI must be given the CA to talk to a TLS control plane.

---

## 12. Build, deploy, cross-compile

- `make build` (three binaries), `make agents` (cross-compile the agent to the
  full arch matrix into `bin/agents/`), `make test`, `make vet`, `make cover`.
- `deploy/Dockerfile` — static, non-root server image that also bakes in the
  cross-compiled agents for `/manage`.
- `deploy/docker-compose.yml` — server + PostgreSQL + Redis (no web).
- The agent is pure Go and cross-compiles to linux/darwin/windows/BSD across
  amd64/arm64/arm/386/riscv64/ppc64le/s390x/mips64le/loong64.

---

## 13. Testing

Unit + integration tests over the in-memory store (no external services):
- `service/fleet_test.go`, `service/join_test.go` — join lifecycle, auto-register
  idempotency (machine-id dedupe), approval gate, max-uses/expiry/revoke,
  heartbeat→health→offline transitions.
- `httpapi/server_test.go` — full HTTP flow: create key → join → heartbeat → run.
- `agent/pyrun/pyrun_test.go` — Python execution + interpreter discovery.

All flows have also been driven end-to-end against a running server/agent.

---

## 14. Extension seams — where the planned update lands

The next update (broker push, task state machine, batching) fits the existing seams:

1. **Message broker push instead of polling.** ✅ *Landed.* `RunModule` publishes
   to a `Notifier` port after `CreateTask`; `WorkStore` stays the source of truth
   and the agent still fetches the task over the authenticated API, so a wake
   carries no payload and is idempotent. Two adapters satisfy the port:
   `internal/eventbus` (in-process, zero-dep, single node — the default, wired to
   SSE) and `internal/dispatch` (NATS, `-tags nats`), which fans each wake to
   every control-plane node so the node holding an agent's stream can deliver it.
   The poll ticker remains as the backstop. As predicted, this was an adapter
   swap: the service layer is unchanged and unaware of which is in use.
2. **Task state machine + retries/backoff.** `TaskStatus` currently has
   pending/dispatched/succeeded/failed and `Job` has none. Extend the enum
   (Scheduled/Deferred/InProgress/Completed/Failed/Canceled), add retry-count +
   next-attempt fields to `Task`, and move `ClaimTasks`/`CompleteTask` to explicit
   transitions with a reconciler for leases/backoff. This is a domain + service +
   `WorkStore` change, fully isolated from transport.
3. **Command batching to dynamic subsets.** Already largely present: `RunModule`
   takes a `store.SystemFilter` (region/tag/project/env/provider) and fans out in
   one `POST /api/v1/jobs` call. The update deepens the selector (capabilities,
   multiple tags, label selectors) — an additive change to the filter + matcher.

---

## 15. Known gaps & roadmap

- **Persistence:** ✅ durable snapshot persistence lands via `ARMADA_STATE_FILE`
  (RAM-speed store that survives restart/reboot). Wiring the PostgreSQL adapter
  (schema ready) is the next step for multi-node scale.
- **Real metrics:** ✅ the agent now collects real host metrics per platform —
  CPU/mem/disk/load/net/temp on Linux (procfs/sysfs/statfs), CPU/mem/disk on
  Windows (kernel32), graceful zeros elsewhere (`internal/agent/metrics*.go`).
- **Then:** the broker/state-machine/batching update above; gRPC + SDKs;
  OAuth2/OIDC + RBAC; module signing + sandbox; Prometheus/OTel; file transfer.
