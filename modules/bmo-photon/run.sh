#!/bin/sh
set -eu

bmo_repo_dir=${BMO_REPO_DIR:-"$HOME/advx-bmo"}
bridge_dir=${BMO_PHOTON_BRIDGE_DIR:-"$bmo_repo_dir/photon_bridge"}

if [ ! -f "$bridge_dir/package.json" ]; then
	echo "bmo-photon: bridge not found at $bridge_dir" >&2
	echo "bmo-photon: clone https://github.com/tulip627722-byte/advx-bmo or set BMO_REPO_DIR" >&2
	exit 1
fi

if [ ! -f "$bridge_dir/.env" ]; then
	echo "bmo-photon: missing $bridge_dir/.env" >&2
	echo "bmo-photon: copy .env.example to .env and add the Telegram token and local contacts" >&2
	exit 1
fi

if ! command -v pnpm >/dev/null 2>&1; then
	echo "bmo-photon: pnpm is required but was not found on PATH" >&2
	exit 1
fi

cd "$bridge_dir"

# The bridge intentionally keeps credentials outside Git. Export its local
# configuration into the supervised process without printing any values.
set -a
# shellcheck disable=SC1091
. ./.env
set +a

exec pnpm start
