#!/usr/bin/env bash
# Runs the Linux agent for local development; `make run-agent` calls this
# (inside WSL on Windows).
#
# Server URL: $ULM_SERVER if set; otherwise localhost:8080 when reachable
# (WSL "mirrored" networking or a native Linux box); otherwise the Windows
# host through the default gateway (WSL "NAT" networking).
#
# API key: $ULM_API_KEY, or api_key in deploy/dev/agent.local.yaml
# (git-ignored; copy agent.yaml to it and paste the key from `ulm-server init`).
set -euo pipefail
cd "$(dirname "$0")/../.."

SRC=./bin/ulm-agent-linux-amd64
[ "$(uname -m)" = "aarch64" ] && SRC=./bin/ulm-agent-linux-arm64
# Run a copy inside WSL's own filesystem: executing a binary straight from
# /mnt/<drive> after it was rebuilt on Windows can run stale cached pages
# and segfault. The copy also lets you rebuild while the agent runs.
BIN=/tmp/ulm-agent-dev
cp "$SRC" "$BIN"
chmod +x "$BIN"

CONFIG=${ULM_AGENT_CONFIG:-deploy/dev/agent.local.yaml}
[ -f "$CONFIG" ] || CONFIG=deploy/dev/agent.yaml

reachable() { timeout 2 bash -c "</dev/tcp/$1/$2" 2>/dev/null; }

if [ -z "${ULM_SERVER:-}" ]; then
  if reachable 127.0.0.1 8080; then
    export ULM_SERVER=http://127.0.0.1:8080
  else
    GW=$(ip route show default | awk '{print $3; exit}')
    if reachable "$GW" 8080; then
      export ULM_SERVER="http://$GW:8080"
    else
      echo "Cannot reach ulm-server on 127.0.0.1:8080 or $GW:8080." >&2
      echo "Is 'make run-server' running? On WSL NAT networking, allow port 8080 in Windows Firewall, or set ULM_SERVER." >&2
      exit 1
    fi
  fi
fi

echo "ulm-agent → $ULM_SERVER (config $CONFIG)"
exec "$BIN" -config "$CONFIG"
