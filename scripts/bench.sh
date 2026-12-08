#!/usr/bin/env bash
set -euo pipefail

# Live throughput and latency benchmark for TetherX over ADB (and optional AOA).
# Respects MTP-safe defaults: AOA is only benchmarked if TETHERX_BENCH_AOA=1 is set.

TETHERX_BIN="${TETHERX_BIN:-./tetherx}"
SERIAL="${1:-${TETHERX_SERIAL:-}}"
TEST_URL="${TETHERX_BENCH_URL:-https://speed.cloudflare.com/__down?bytes=10485760}"
FALLBACK_URL="https://ifconfig.me"

if [ ! -x "$TETHERX_BIN" ]; then
  echo "Building tetherx into /tmp/tetherx-bench..."
  TETHERX_BIN="/tmp/tetherx-bench"
  go build -o "$TETHERX_BIN" ./cmd/tetherx
fi

if [ -z "$SERIAL" ]; then
  SERIAL=$(adb devices | awk 'NR>1 && $2=="device" {print $1; exit}')
fi

if [ -z "$SERIAL" ]; then
  echo "Error: no authorized ADB device found. Plug in an Android device with USB Debugging or pass <serial>." >&2
  exit 1
fi

TMPDIR_BENCH=$(mktemp -d /tmp/tetherx-bench.XXXXXX)
DAEMON_PID=""
cleanup() {
  if [ -n "$DAEMON_PID" ] && kill -0 "$DAEMON_PID" 2>/dev/null; then
    kill "$DAEMON_PID" 2>/dev/null || true
    wait "$DAEMON_PID" 2>/dev/null || true
  fi
  rm -rf "$TMPDIR_BENCH"
}
trap cleanup EXIT

SOCK="$TMPDIR_BENCH/tetherx.sock"
CFG="$TMPDIR_BENCH/config.toml"
cat > "$CFG" <<'EOF'
[transport]
preferred = "auto"
aoa_auto_switch = false

[network]
mode = "forward"
ipv6_mode = "auto"
mtu = 1500

[proxy]
socks5_addr = "127.0.0.1:11080"
http_addr = "127.0.0.1:18080"

[control]
webui_addr = "127.0.0.1:17421"
EOF

echo "Starting temporary TetherX daemon for device $SERIAL..."
"$TETHERX_BIN" daemon \
  --config "$CFG" \
  --runtime-dir "$TMPDIR_BENCH/run" \
  --state-dir "$TMPDIR_BENCH/state" \
  --socket "$SOCK" >"$TMPDIR_BENCH/daemon.log" 2>&1 &
DAEMON_PID=$!

for _ in $(seq 1 30); do
  if [ -S "$SOCK" ]; then
    break
  fi
  sleep 0.2
done

if [ ! -S "$SOCK" ]; then
  echo "Daemon failed to start; log:" >&2
  cat "$TMPDIR_BENCH/daemon.log" >&2
  exit 1
fi

bench_transport() {
  local mode_transport="$1"
  echo ""
  echo "=== Benchmarking transport=$mode_transport (serial=$SERIAL) ==="
  "$TETHERX_BIN" up --socket "$SOCK" --mode forward --transport "$mode_transport" "$SERIAL"
  sleep 1
  "$TETHERX_BIN" status --socket "$SOCK"

  local rtt_ms speed_bps speed_mbps
  rtt_ms=$(curl -sS --socks5-hostname 127.0.0.1:11080 -o /dev/null -w '%{time_starttransfer}' "$FALLBACK_URL" 2>/dev/null || echo "0")
  if speed_bps=$(curl -fsS --max-time 20 --socks5-hostname 127.0.0.1:11080 -o /dev/null -w '%{speed_download}' "$TEST_URL" 2>/dev/null); then
    speed_mbps=$(awk -v b="$speed_bps" 'BEGIN { printf "%.2f", (b * 8) / 1000000 }')
    printf "| %-10s | %8s Mbps | TTFB %s s |\n" "$mode_transport" "$speed_mbps" "$rtt_ms"
  else
    echo "Fallback probe via $FALLBACK_URL:"
    curl -fsS --socks5-hostname 127.0.0.1:11080 "$FALLBACK_URL" && echo ""
  fi
}

bench_transport "adb"

if [ "${TETHERX_BENCH_AOA:-0}" = "1" ]; then
  bench_transport "aoa"
else
  echo ""
  echo "(Skipping AOA benchmark to preserve MTP; set TETHERX_BENCH_AOA=1 to benchmark USB AOA.)"
fi

"$TETHERX_BIN" down --socket "$SOCK" "$SERIAL" || true
