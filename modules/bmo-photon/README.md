# BMO Photon messaging module

This optional module lets Armada supervise the Orange Pi side of the
[physical BMO project](https://github.com/tulip627722-byte/advx-bmo).
The BMO firmware owns voice, touch, expressions and Tuya hardware behaviour.
The `photon_bridge` service owns the Spectrum Telegram connection, the
contact whitelist and the confirmed-message lifecycle.

The split keeps credentials and network work on the Orange Pi while Armada
adds the operational guarantees needed by an always-on desk companion:

- start the message bridge with the rest of the box;
- restart it after an unexpected exit;
- expose current state through `armada ls`;
- retain a bounded error/output tail through `armada logs`;
- keep Telegram credentials out of both repositories.

## Install on the Orange Pi

The Armada daemon must already be running. Clone and configure BMO beside the
default `~/armada-advx` checkout:

```sh
git clone https://github.com/tulip627722-byte/advx-bmo ~/advx-bmo
cd ~/advx-bmo/photon_bridge
cp .env.example .env
# Edit .env with TELEGRAM_BOT_TOKEN and your local contact whitelist.
pnpm install --frozen-lockfile

cd ~/armada-advx
sh modules/bmo-photon/install.sh
```

If BMO is checked out somewhere else, set `BMO_REPO_DIR` for the Armada
daemon before registering the module. `BMO_PHOTON_BRIDGE_DIR` can point
directly to the bridge directory when a custom layout is required.

## Behaviour and safety

The bridge does not send from raw speech. Its lifecycle remains:

```text
draft -> awaiting_confirmation -> sending -> sent | failed | cancelled
```

Every outbound message requires a fresh touchscreen confirmation. Recipients
come from a local whitelist, uncertain deliveries are never retried
automatically, and the Telegram token lives only in `photon_bridge/.env`.

Check the supervised service with:

```sh
armada ls
armada logs <task-id>
```

Removing the Armada task stops supervision but does not delete BMO drafts,
contacts or credentials:

```sh
armada rm <task-id>
```
