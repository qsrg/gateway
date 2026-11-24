#!/usr/bin/env bash
# e2e 冒烟：起依赖已就绪（本机 etcd :2379、MySQL :3306/gateway_test、HTTP 上游 :19001 可选）。
# 流程：构建 → 起 2 个 MCP 上游 + 网关 → 注册 → 聚合/直连调用 → 控制台查询 → lease 摘除 → 清理。
set -euo pipefail
cd "$(dirname "$0")/.."

GW=http://127.0.0.1:18080
TOKEN=e2e-token
PIDS=()
cleanup() {
  for pid in "${PIDS[@]:-}"; do kill "$pid" 2>/dev/null || true; done
  docker exec etcd etcdctl del /mcp-gateway-e2e/servers/ --prefix >/dev/null 2>&1 || true
}
trap cleanup EXIT

step() { echo; echo "==== $* ===="; }
fail() { echo "E2E FAIL: $*" >&2; exit 1; }

step "构建"
go build -o bin/gateway . || fail "build gateway"
go build -o bin/demo-upstream ./cmd/demo-upstream || fail "build demo-upstream"

step "启动上游与网关"
./bin/demo-upstream -addr 127.0.0.1:18101 & PIDS+=($!)
./bin/demo-upstream -addr 127.0.0.1:18102 & PIDS+=($!)
python3 -m http.server 19011 --directory /tmp >/dev/null 2>&1 & PIDS+=($!)
./bin/gateway -f etc/e2e.yaml & PIDS+=($!)
sleep 2

step "注册 demo1/demo2"
for i in 1 2; do
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW/_admin/mcp-servers" \
    -H "X-Register-Token: $TOKEN" -d "{\"name\":\"demo$i\",\"url\":\"http://127.0.0.1:1810$i\"}")
  [ "$code" = "201" ] || fail "register demo$i: HTTP $code"
done

step "聚合端点：initialize + tools/list + tools/call"
SID=$(curl -si -X POST "$GW/mcp" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  | grep -i mcp-session-id | tr -d '\r' | awk '{print $2}')
[ -n "$SID" ] || fail "no session id"
NAMES=$(curl -s -X POST "$GW/mcp" -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' \
  | python3 -c 'import json,sys; print(",".join(sorted(t["name"] for t in json.load(sys.stdin)["result"]["tools"])))')
[ "$NAMES" = "demo1__add,demo1__echo,demo2__add,demo2__echo" ] || fail "tools/list = $NAMES"
TEXT=$(curl -s -X POST "$GW/mcp" -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"demo1__echo","arguments":{"message":"e2e"}}}' \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["content"][0]["text"])')
[ "$TEXT" = "echo: e2e" ] || fail "tools/call = $TEXT"

step "直连端点"
DSID=$(curl -si -X POST "$GW/mcp/demo1" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  | grep -i mcp-session-id | tr -d '\r' | awk '{print $2}')
DNAMES=$(curl -s -X POST "$GW/mcp/demo1" -H 'Content-Type: application/json' -H "Mcp-Session-Id: $DSID" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' \
  | python3 -c 'import json,sys; print(",".join(sorted(t["name"] for t in json.load(sys.stdin)["result"]["tools"])))')
[ "$DNAMES" = "add,echo" ] || fail "direct tools/list = $DNAMES"

step "常规 API 面：前缀路由 + 去前缀"
# 记录请求前的 api 调用总数，之后用「总数增加」断言本次请求真正入库（不受历史数据影响）。
api_before=$(curl -sf "$GW/_console/api/calls?plane=api" | python3 -c 'import json,sys; print(json.load(sys.stdin)["total"])')
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/api/demo/")
# stripPrefix 失效时上游会收到 /api/demo/ 路径并返回 404，200 即证明去前缀正确。
[ "$code" = "200" ] || fail "api proxy /api/demo/: HTTP $code"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/no/such/route")
[ "$code" = "404" ] || fail "unmatched route should 404, got $code"

step "控制台：状态/会话/调用信息/审计"
curl -sf "$GW/_console/api/status" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["servers"]==2, d' || fail "console status"
curl -sf "$GW/_console/api/sessions" | python3 -c 'import json,sys; assert len(json.load(sys.stdin))>=2' || fail "console sessions"

# calls 异步批量落库：条件轮询替代固定 sleep（评审 Minor #4）。
wait_calls() { # $1=plane $2=期望最小 total
  local plane=$1 want=$2 total
  for _ in $(seq 1 20); do
    total=$(curl -sf "$GW/_console/api/calls?plane=$plane" | python3 -c 'import json,sys; print(json.load(sys.stdin)["total"])' 2>/dev/null || echo 0)
    [ "$total" -ge "$want" ] && return 0
    sleep 0.5
  done
  echo "calls plane=$plane total=$total, want >= $want" >&2
  return 1
}
wait_calls mcp 1 || fail "console calls (mcp)"
wait_calls api "$((api_before+1))" || fail "console calls (api)：本次 API 请求未入库"
curl -sf "$GW/_console/api/audits?action=register" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["total"]>=2, d' || fail "console audits"

step "lease 到期自动摘除（demo1 无心跳，demo2 心跳保活，TTL=4s）"
# demo2 每 2s 心跳一次保持注册；demo1 不续约，应在 4s 后被摘除。
(
  while true; do
    curl -s -o /dev/null -X POST "$GW/_admin/mcp-servers/demo2/heartbeat" \
      -H "X-Register-Token: $TOKEN" -d '{"name":"demo2","url":"http://127.0.0.1:18102"}'
    sleep 2
  done
) & PIDS+=($!)
sleep 6
NAMES=$(curl -s -X POST "$GW/mcp" -H 'Content-Type: application/json' -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/list"}' \
  | python3 -c 'import json,sys; print(",".join(sorted(t["name"] for t in json.load(sys.stdin)["result"]["tools"])))')
[ "$NAMES" = "demo2__add,demo2__echo" ] || fail "after lease expiry tools/list = $NAMES"

step "注销 demo2"
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW/_admin/mcp-servers/demo2" -H "X-Register-Token: $TOKEN")
[ "$code" = "200" ] || fail "deregister: HTTP $code"

echo
echo "E2E PASS"
