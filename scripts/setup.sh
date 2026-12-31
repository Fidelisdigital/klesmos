#!/usr/bin/env bash
# Klesmos one-command local setup: pinned upstream Canopy, isolated data,
# build node+plugin+API+web, start stack, print version/health/height.
# Usage: bash scripts/setup.sh [--fresh]   (--fresh resets local chain data)
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UPSTREAM_COMMIT="864354c"
UPSTREAM_DIR="${KLESMOS_UPSTREAM_DIR:-$ROOT/../canopy-upstream}"
DATA_DIR="$ROOT/live/data"
HOME_DIR="$ROOT/live/home"
export KLESMOS_NODE_PASSWORD="${KLESMOS_NODE_PASSWORD:-klesmos-local-check}"
export KLESMOS_UNBONDING_BLOCKS="${KLESMOS_UNBONDING_BLOCKS:-10}"
# Redwood Fast BFT (upstream PR #648, in pinned 864354c): KLESMOS_REDWOOD=1
# sets proposerMode=stakeWeightedRoundRobin, 500ms pacing, and scales
# Klesmos duration presets (tier/unbonding/UI) via KLESMOS_BLOCK_TIME_MS=500.
if [ "${KLESMOS_REDWOOD:-0}" = "1" ]; then export KLESMOS_BLOCK_TIME_MS="${KLESMOS_BLOCK_TIME_MS:-500}"; else export KLESMOS_BLOCK_TIME_MS="${KLESMOS_BLOCK_TIME_MS:-20000}"; fi
echo "block time: ${KLESMOS_BLOCK_TIME_MS}ms redwood=${KLESMOS_REDWOOD:-0}"

for tool in go node npm git python3 curl; do
  command -v "$tool" >/dev/null || { echo "MISSING TOOL: $tool"; exit 1; }
done
echo "go: $(go version) | node: $(node --version) | npm: $(npm --version)"

# Stop only our own stack processes if running.
pkill -f "$ROOT/live/canopy start" 2>/dev/null || true
pkill -f "$ROOT/live/klesmos-api" 2>/dev/null || true
pkill -f "vite --port 5173" 2>/dev/null || true
sleep 2
for port in 5173 8080 50000 50001 50002 50003 50010; do
  if (echo > "/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    echo "PORT BUSY: $port (stop the process using it, then rerun)"; exit 1
  fi
done

# Pinned upstream Canopy; never build against an unverified checkout.
if [ ! -d "$UPSTREAM_DIR/.git" ]; then
  git clone https://github.com/canopy-network/canopy.git "$UPSTREAM_DIR"
fi
git -C "$UPSTREAM_DIR" fetch --quiet origin || true
git -C "$UPSTREAM_DIR" checkout --quiet "$UPSTREAM_COMMIT"
GOT="$(git -C "$UPSTREAM_DIR" rev-parse --short HEAD)"
[ "$GOT" = "$UPSTREAM_COMMIT" ] || { echo "UPSTREAM MISMATCH: got $GOT want $UPSTREAM_COMMIT"; exit 1; }
echo "upstream canopy: $GOT"

mkdir -p "$ROOT/live/plugin/go" "$DATA_DIR/plugin/go" "$HOME_DIR"
if [ "${1:-}" = "--fresh" ]; then
  echo "FRESH: resetting local chain data in $DATA_DIR"
  rm -rf "$DATA_DIR" "$HOME_DIR"
  mkdir -p "$DATA_DIR/plugin/go" "$HOME_DIR"
fi
ln -sfn "$DATA_DIR" "$HOME_DIR/.canopy"

# Build everything.
mkdir -p "$UPSTREAM_DIR/cmd/rpc/web/explorer/dist" "$UPSTREAM_DIR/cmd/rpc/web/wallet/out"
touch "$UPSTREAM_DIR/cmd/rpc/web/explorer/dist/index.html" "$UPSTREAM_DIR/cmd/rpc/web/wallet/out/index.html"
(cd "$UPSTREAM_DIR" && go build -o "$ROOT/live/canopy" ./cmd/main/...)
(cd "$ROOT/chain" && go build -o "$ROOT/live/plugin/go/go-plugin" . && go build -o "$ROOT/live/fund" ./cmd/fund)
cp "$UPSTREAM_DIR/plugin/go/pluginctl.sh" "$ROOT/live/plugin/go/pluginctl.sh"
cp "$ROOT/live/plugin/go/go-plugin" "$ROOT/live/plugin/go/pluginctl.sh" "$DATA_DIR/plugin/go/"
(cd "$ROOT" && go build -o live/klesmos-api ./api)
(cd "$ROOT/web" && npm ci --silent && npm run build --silent)

# First start creates config/genesis/validator with known local password.
export PATH="$DATA_DIR/plugin/go:$PATH" HOME="$HOME_DIR" \
  CANOPY_DATA_DIR="$DATA_DIR" CANOPY_PLUGIN_HOME="$DATA_DIR/plugin/go"
if [ ! -f "$DATA_DIR/config.json" ]; then
  timeout 12 "$ROOT/live/canopy" start --password "$KLESMOS_NODE_PASSWORD" \
    --nickname klesmos-validator > "$ROOT/live/node-init.log" 2>&1 || true
fi
python3 - "$DATA_DIR" <<'PY'
import json, sys
p = sys.argv[1] + "/config.json"
d = json.load(open(p))
d["dataDirPath"] = sys.argv[1]; d["plugin"] = "go"; d["autoUpdate"] = False
import os
if os.environ.get("KLESMOS_REDWOOD") == "1":
    d["proposerMode"] = "stakeWeightedRoundRobin"; d["roundRobinBlockIntervalMS"] = 500
    d["blockConsensusLeadTimeMS"] = 175; d["maximumFutureBlockTimeMS"] = 1000; d["runVDF"] = False
else:
    d["proposerMode"] = "vrf"
print("proposerMode:", d.get("proposerMode"), "roundRobinBlockIntervalMS:", d.get("roundRobinBlockIntervalMS"))
d.setdefault("pluginAutoUpdate", {})["enabled"] = False
json.dump(d, open(p, "w"), indent=2)
print("config ok:", d["dataDirPath"], d["plugin"], d["autoUpdate"])
PY
cp "$ROOT/live/plugin/go/go-plugin" "$ROOT/live/plugin/go/pluginctl.sh" "$DATA_DIR/plugin/go/"

# Start stack.
nohup "$ROOT/live/canopy" start --data-dir "$DATA_DIR" --password "$KLESMOS_NODE_PASSWORD" \
  --nickname klesmos-validator > "$ROOT/live/node.log" 2>&1 &
sleep 10
GENESIS="$DATA_DIR/genesis.json" KLESMOS_FAUCET_ENABLED=1 \
  KLESMOS_FUND_BIN="$ROOT/live/fund" KLESMOS_NETWORK=local \
  nohup "$ROOT/live/klesmos-api" > "$ROOT/live/api.log" 2>&1 &
nohup bash -c "cd '$ROOT/web' && npx vite --port 5173 --host 127.0.0.1" \
  > "$ROOT/live/web.log" 2>&1 &
for i in $(seq 1 30); do
  curl -sf http://127.0.0.1:8080/api/status >/dev/null 2>&1 && break
  sleep 2
done
echo "--- status ---"; curl -s http://127.0.0.1:8080/api/status; echo
echo "--- fee pool ---"; curl -s http://127.0.0.1:8080/api/fee-pool; echo
echo "--- plugin log ---"; head -1 /tmp/plugin/go-plugin.log || true
grep -m1 'const Version' "$ROOT/api/main.go"
grep -m1 "const VERSION" "$ROOT/web/src/App.tsx"
grep -m1 'PluginBuild =' "$ROOT/chain/contract/plugin.go"
echo "OPEN: http://localhost:5173  (create account, fund in browser, register, post bond)"
