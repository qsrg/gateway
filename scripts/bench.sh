#!/usr/bin/env bash
# 基础压测：对运行中的网关发 tools/call。
# 用法：GATEWAY_URL=http://127.0.0.1:8080 bash scripts/bench.sh [总请求数] [并发]
# 前置：网关已运行，demo-upstream 在 19101（脚本会自动注册 bench server）。
set -euo pipefail
cd "$(dirname "$0")/.."

GW=${GATEWAY_URL:-http://127.0.0.1:8080}
N=${1:-200}
C=${2:-10}
TOKEN=${REGISTER_TOKEN:-change-me}

echo "目标: $GW  请求数: $N  并发: $C"

curl -s -o /dev/null -X POST "$GW/_admin/mcp-servers" -H "X-Register-Token: $TOKEN" \
  -d '{"name":"bench","url":"http://127.0.0.1:19101"}' || true

SID=$(curl -si -X POST "$GW/mcp" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  | grep -i mcp-session-id | tr -d '\r' | awk '{print $2}')
[ -n "$SID" ] || { echo "initialize failed"; exit 1; }

BODY='{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bench__echo","arguments":{"message":"bench"}}}'
export GW SID BODY

start=$(python3 -c 'import time; print(time.time())')
seq "$N" | xargs -P "$C" -I{} curl -s -o /dev/null -X POST "$GW/mcp" \
  -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" -d "$BODY"
end=$(python3 -c 'import time; print(time.time())')

python3 -c "
start, end, n, c = $start, $end, $N, $C
dur = end - start
print(f'完成 {n} 请求，并发 {c}，耗时 {dur:.2f}s，约 {n/dur:.0f} QPS')
"
