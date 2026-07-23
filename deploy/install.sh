#!/bin/sh
# Install Armada as an always-on boot service on this Linux box (built for the
# Orange Pi, works on any systemd Linux). Run it *on the board*, from the repo
# checkout or next to a prebuilt binary:
#
#   sh deploy/install.sh
#
# It installs the armada binary to /usr/local/bin, writes a systemd unit that
# runs `armada daemon` as you, and enables it so the daemon comes up on every
# boot. Re-run any time to update.
set -eu

USER_NAME="${SUDO_USER:-$(id -un)}"
USER_HOME="$(getent passwd "$USER_NAME" | cut -d: -f6)"
[ -n "$USER_HOME" ] || USER_HOME="$HOME"

# 1. Find or build the binary.
BIN=""
for cand in ./bin/armada-linux-arm64 ./bin/armada ./armada; do
	[ -x "$cand" ] && BIN="$cand" && break
done
if [ -z "$BIN" ]; then
	if command -v go >/dev/null 2>&1; then
		echo "[armada] building from source..."
		( cd "$(dirname "$0")/.." && go build -trimpath -ldflags "-s -w" -o bin/armada ./cmd/armada )
		BIN="$(dirname "$0")/../bin/armada"
	else
		echo "[armada] no binary found and Go is not installed." >&2
		echo "         Build on your PC with 'make arm64' and scp bin/armada-linux-arm64 next to this script." >&2
		exit 1
	fi
fi

echo "[armada] installing $BIN -> /usr/local/bin/armada"
sudo install -m0755 "$BIN" /usr/local/bin/armada

# 2. Prepare the state directory (your data, your box).
sudo -u "$USER_NAME" mkdir -p "$USER_HOME/.armada"

# 3. Install the systemd unit, substituting the user and home.
UNIT_SRC="$(dirname "$0")/armada.service"
echo "[armada] installing systemd unit for user $USER_NAME"
sed -e "s|__USER__|$USER_NAME|g" -e "s|__HOME__|$USER_HOME|g" "$UNIT_SRC" \
	| sudo tee /etc/systemd/system/armada.service >/dev/null

# 4. Enable + start on boot.
sudo systemctl daemon-reload
sudo systemctl enable --now armada.service

echo
echo "[armada] done — the daemon is running and will start on every boot."
echo "         Check it:   armada status"
echo "         Add work:   armada add --name hello 'echo hi'"
echo "         Talk to it:  armada do \"back up my notes every hour\"   (needs a local model)"
echo
echo "         For the brain, install Ollama and pull a small model:"
echo "           curl -fsSL https://ollama.com/install.sh | sh"
echo "           ollama pull llama3.2:3b        # or qwen2.5:3b"
echo "         (On the 2GB board, stick to a 1B–3B model.)"
