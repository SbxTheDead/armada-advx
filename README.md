# Armada

**A personal daemon for a machine that is yours.**

We talk to AI every day, but it lives on someone else's servers — close the tab
and it's gone. Armada is the opposite: a single, small program that lives on one
machine on your desk, owns your data on your own disk, keeps your work running,
and gets things done while you sleep. No control plane. No account. No cloud.

It's built to run on a low-power always-on box — a mini PC, a homelab node, or a
`$40` ARM board like the Orange Pi — and answer to nobody but you.

```
                 ┌───────────────────────────────┐
   you  ──CLI──▶ │   armada daemon (127.0.0.1)   │   ← always on, on your box
                 │                               │
                 │   • task store  (~/.armada)   │   your data, your disk
                 │   • supervisor  (keeps work   │   services stay up;
                 │       alive / on schedule)    │   scheduled jobs repeat
                 │   • brain  (plain language →  │   local model by default;
                 │       a task, run locally)    │   nothing leaves the box
                 └───────────────────────────────┘
```

---

## What it does

- **Keeps your work running.** Declare a *service* and the daemon supervises it —
  restarting it with backoff if it ever exits — until you remove it.
- **Works while you sleep.** Declare a *scheduled* task and it runs on its own
  cadence, all night, and reports back.
- **Understands plain language.** `armada do "back up my notes every hour"` asks
  the daemon's brain to turn that into a concrete task and runs it.
- **Tells you what it did.** `armada digest` is your morning note: what ran,
  what finished, what failed — with a short summary in the daemon's own voice.
- **Owns your data.** Everything lives in a single JSON file under `~/.armada`.
  The API binds to loopback only. Nothing is sent anywhere.

---

## Quick start

Requires Go 1.26+ (to build). Zero third-party dependencies — standard library only.

```sh
make build                      # -> bin/armada

# 1. Run the daemon (a service unit keeps it alive for real; see Deploy below).
./bin/armada daemon &

# 2. Give it work.
./bin/armada add --name notes-sync --kind scheduled --every 1h 'rsync -a ~/notes ~/backup/notes'
./bin/armada add --name devserver 'python3 -m http.server 8000'

# 3. See what it's doing.
./bin/armada ls
./bin/armada status

# 4. In the morning, ask what happened.
./bin/armada digest --since 12h
```

### Optional modules

Armada can also keep companion services alive. The
[BMO Photon messaging module](modules/bmo-photon/) supervises the Spectrum
Telegram bridge for a physical Tuya BMO on an Orange Pi, including restart,
status and log visibility:

```sh
sh modules/bmo-photon/install.sh
```

The module is opt-in and keeps all messaging credentials in the BMO checkout,
outside Armada's repository and state file.

### Talk to it in plain language

With a model available (see [The brain](#the-brain)), skip the flags entirely:

```sh
armada do "every morning at 7, pull my three news feeds into ~/news.md"
# the daemon understood that as:
#   morning news digest  (scheduled/python)
#   <a small python script it wrote>
```

---

## Commands

| Command | What it does |
| --- | --- |
| `armada daemon` | Run the daemon (keep it alive; the service unit does that for you). |
| `armada do <goal…>` | Turn a plain-language request into a task and run it. |
| `armada add [flags] <body>` | Declare a task directly. |
| `armada ls` | List tasks and their live state. |
| `armada digest [--since 12h]` | What the daemon did while you were away. |
| `armada status` | Daemon health + active brain at a glance. |
| `armada logs <id>` | A task's most recent output. |
| `armada rm <id>` | Remove a task. |

`add` flags: `--name`, `--kind service|scheduled`, `--runtime command|python|binary`,
`--every DURATION` (e.g. `30m`, `6h`), `--arg VALUE` (repeatable).

---

## The brain

The brain is the only part of Armada that talks to a language model, and it is
**local-first by design**: the default backend is a model running on the *same
machine* via [Ollama](https://ollama.com), so on the box that is yours, your
words never have to leave it.

```sh
# Local (default) — nothing leaves the machine:
curl -fsSL https://ollama.com/install.sh | sh
ollama pull llama3.2:3b            # or qwen2.5:3b; keep it small on a 2GB board
# ARMADA_BRAIN defaults to ollama, ARMADA_BRAIN_MODEL to llama3.2:3b

# Cloud (opt-in) — more capable, but prompts leave the box:
export ARMADA_BRAIN=anthropic
export ANTHROPIC_API_KEY=sk-ant-...
```

With no model configured (`ARMADA_BRAIN=off`) the daemon still runs and
`add`/`ls`/`digest` all work — only `armada do` needs a brain.

Both backends are spoken to over plain HTTP with no SDK, which is why Armada
stays dependency-free and small enough to leave the 2 GB on a tiny board for the
model.

---

## Deploy: always-on, starts on boot

Built for a low-power Linux box you leave running. On the board:

```sh
sh deploy/install.sh
```

That installs the binary to `/usr/local/bin`, writes a `systemd` unit that runs
`armada daemon` as you, and enables it — so the daemon is up on every boot and
survives crashes. State stays in `~/.armada`; the API stays on loopback.

**Cross-compiling for an ARM board (e.g. Orange Pi 3B) from your PC:**

```sh
make arm64                          # -> bin/armada-linux-arm64 (static, ~9MB)
scp bin/armada-linux-arm64 pi@board:~/armada
ssh pi@board 'sudo install -m0755 ~/armada /usr/local/bin/armada'
# then run deploy/install.sh on the board
```

---

## Configuration

| Env | Purpose |
| --- | --- |
| `ARMADA_ADDR` | Loopback API address (default `127.0.0.1:8099`). |
| `ARMADA_STATE_FILE` | Task state file (default `~/.armada/tasks.json`). |
| `ARMADA_BRAIN` | `ollama` (default) · `anthropic` · `off`. |
| `ARMADA_BRAIN_MODEL` | Model name (defaults per backend). |
| `ARMADA_OLLAMA_URL` | Local Ollama endpoint (default `http://127.0.0.1:11434`). |
| `ANTHROPIC_API_KEY` | Required when `ARMADA_BRAIN=anthropic`. |
| `ARMADA_PYTHON` | Interpreter for `python`-runtime tasks. |

---

## Design

One binary, one process, one file.

```
cmd/armada/            the daemon and its own loopback client (one binary)
internal/daemon/       task model, JSON store, supervisor, local API, digest
internal/brain/        plain-language → task; local (Ollama) + cloud (Claude) backends
internal/agent/        the reused process primitives:
  proc/                supervised child process (pid, output tail, graceful stop)
  pyrun/ nativerun/    python + native runtimes
```

- **Services** are kept alive: an exit is treated as a crash and restarted with
  backoff. **Scheduled** tasks run to completion, then wait out their interval.
- The store is a single JSON file written atomically on every change — the file
  *is* the state, and it never leaves the machine.
- The HTTP API is bound to `127.0.0.1`; the CLI and any future UI are just
  clients of it.

## Build & test

```sh
make build     # bin/armada
make test      # unit tests (no external services, no network)
make vet
make arm64     # cross-compile for the Orange Pi / any arm64 Linux board
```
