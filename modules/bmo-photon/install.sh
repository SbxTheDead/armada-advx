#!/bin/sh
set -eu

module_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
armada_bin=${ARMADA_BIN:-armada}

if ! command -v "$armada_bin" >/dev/null 2>&1; then
	echo "bmo-photon: armada is not installed or is not on PATH" >&2
	exit 1
fi

if ! "$armada_bin" status >/dev/null 2>&1; then
	echo "bmo-photon: cannot reach the Armada daemon; start it before installing the module" >&2
	exit 1
fi

"$armada_bin" add \
	--name bmo-photon \
	--kind service \
	--runtime binary \
	"$module_dir/run.sh"

echo "bmo-photon: registered with Armada"
echo "bmo-photon: use 'armada ls' and 'armada logs <task-id>' to inspect it"
