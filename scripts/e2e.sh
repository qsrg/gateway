#!/usr/bin/env bash
# e2e 冒烟：起依赖已就绪（本机 etcd :2379、MySQL :3306/gateway_test、HTTP 上游 :19001 可选）。
# 流程：构建 → MCP 聚合/直连 → 常规 API 静态与自动发现 → 实例上下线 → 控制台查询 → 清理。
set -euo pipefail
cd "$(dirname "$0")/.."

GW=http://127.0.0.1:18080
TOKEN=e2e-token
PIDS=()
cleanup() {
  for pid in "${PIDS[@]:-}"; do kill "$pid" 2>/dev/null || true; done
  docker exec etcd etcdctl del /mcp-gateway-e2e/servers/ --prefix >/dev/null 2>&1 || true
  docker exec etcd etcdctl del /api-services-e2e/ --prefix >/dev/null 2>&1 || true
  if [ -n "${HA_HEADERS:-}" ]; then rm -f "$HA_HEADERS"; fi
}
trap cleanup EXIT

step() { echo; echo "==== $* ===="; }
fail() { echo "E2E FAIL: $*" >&2; exit 1; }

step "构建"
go build -o bin/gateway . || fail "build gateway"
go build -o bin/demo-upstream ./cmd/demo-upstream || fail "build demo-upstream"
go build -o bin/demo-api-upstream ./cmd/demo-api-upstream || fail "build demo-api-upstream"
go build -o bin/testlb ./scripts/testlb || fail "build testlb"

step "启动上游与网关"
./bin/demo-upstream -addr 127.0.0.1:18101 & PIDS+=($!)
./bin/demo-upstream -addr 127.0.0.1:18102 & PIDS+=($!)
python3 -m http.server 19011 --directory /tmp >/dev/null 2>&1 & PIDS+=($!)
./bin/demo-api-upstream -addr 127.0.0.1:18301 -service user-api -prefix /api-services-e2e & API1=$!; PIDS+=($API1)
./bin/demo-api-upstream -addr 127.0.0.1:18302 -service user-api -prefix /api-services-e2e & API2=$!; PIDS+=($API2)
./bin/demo-upstream -addr 127.0.0.1:18111 -tag ha1 & HA1_PID=$!; PIDS+=($HA1_PID)
./bin/demo-upstream -addr 127.0.0.1:18112 -tag ha2 & HA2_PID=$!; PIDS+=($HA2_PID)
./bin/gateway -f etc/e2e.yaml & PIDS+=($!)
./bin/gateway -f etc/e2e-ha-b.yaml & GW_B_PID=$!; PIDS+=($GW_B_PID)
./bin/testlb -listen 127.0.0.1:18090 -upstreams http://127.0.0.1:18080,http://127.0.0.1:18081 & PIDS+=($!)
sleep 2

step "注册 demo1/demo2"
for i in 1 2; do
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW/_admin/mcp-servers" \
    -H "X-Register-Token: $TOKEN" -d "{\"name\":\"demo$i\",\"instanceId\":\"demo$i-i1\",\"url\":\"http://127.0.0.1:1810$i\"}")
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

step "自动发现路由：无需 routes.yaml，微服务直写 etcd"
wait_api_instances() { # $1=期望 user-api 实例数
  local want=$1 count=0
  for _ in $(seq 1 30); do
    count=$(curl -sf "$GW/_console/api/api-services" | python3 -c 'import json,sys; ss=json.load(sys.stdin); print(len(next((s["instances"] for s in ss if s["id"]=="user-api"), [])))' 2>/dev/null || echo -1)
    [ "$count" = "$want" ] && return 0
    sleep 0.5
  done
  echo "user-api instances=$count, want $want" >&2
  return 1
}
wait_api_instances 2 || fail "auto discovery instances"
for _ in 1 2 3 4; do
  body=$(curl -sf "$GW/api/user-api/hello") || fail "auto route request"
  echo "$body" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["path"]=="/hello" and d["service"]=="user-api", d' || fail "auto route body: $body"
done
# 4 次请求应轮询覆盖两个实例。
curl -s "$GW/api/user-api/hello" >/dev/null
ADDRESSES=$(for _ in 1 2 3 4; do curl -sf "$GW/api/user-api/hello"; echo; done | python3 -c 'import json,sys; print(len(set(json.loads(x)["address"] for x in sys.stdin if x.strip())))')
[ "$ADDRESSES" = "2" ] || fail "auto round robin covered $ADDRESSES instances, want 2"

step "实例下线、空池 503 与重新注册恢复"
kill -TERM "$API1"
wait_api_instances 1 || fail "one instance after shutdown"
kill -TERM "$API2"
wait_api_instances 0 || fail "empty after all shutdown"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/api/user-api/hello")
[ "$code" = "503" ] || fail "empty service should 503, got $code"
./bin/demo-api-upstream -addr 127.0.0.1:18301 -service user-api -prefix /api-services-e2e & API1=$!; PIDS+=($API1)
wait_api_instances 1 || fail "service recovered after re-register"
code=$(curl -s -o /dev/null -w '%{http_code}' "$GW/api/user-api/hello")
[ "$code" = "200" ] || fail "auto route after recovery: HTTP $code"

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

step "多网关 + MCP 多实例：注册共享、粘性、去重、全局目录"
LB=http://127.0.0.1:18090
# 同一服务两个实例分别通过两个网关注册，随后独立心跳保活。
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$GW/_admin/mcp-servers" -H "X-Register-Token: $TOKEN" \
  -d '{"name":"ha-mcp","instanceId":"ha1","url":"http://127.0.0.1:18111"}')
[ "$code" = "201" ] || fail "register ha1 via gateway A: $code"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:18081/_admin/mcp-servers" -H "X-Register-Token: $TOKEN" \
  -d '{"name":"ha-mcp","instanceId":"ha2","url":"http://127.0.0.1:18112"}')
[ "$code" = "201" ] || fail "register ha2 via gateway B: $code"
(
  while true; do curl -s -o /dev/null -X POST "$GW/_admin/mcp-servers/ha-mcp/heartbeat" -H "X-Register-Token: $TOKEN" \
    -d '{"name":"ha-mcp","instanceId":"ha1","url":"http://127.0.0.1:18111"}'; sleep 2; done
) & HB_HA1=$!; PIDS+=($HB_HA1)
(
  while true; do curl -s -o /dev/null -X POST "http://127.0.0.1:18081/_admin/mcp-servers/ha-mcp/heartbeat" -H "X-Register-Token: $TOKEN" \
    -d '{"name":"ha-mcp","instanceId":"ha2","url":"http://127.0.0.1:18112"}'; sleep 2; done
) & HB_HA2=$!; PIDS+=($HB_HA2)

HA_HEADERS=$(mktemp)
ha_init() {
  curl -s -D "$HA_HEADERS" -X POST "$LB/mcp" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' >/dev/null
  HA_SID=$(grep -i '^mcp-session-id:' "$HA_HEADERS" | tr -d '\r' | awk '{print $2}')
  HA_OWNER=$(grep -i '^x-gateway-instance:' "$HA_HEADERS" | tr -d '\r' | awk '{print $2}')
  [ -n "$HA_SID" ] || fail "HA initialize returned no session"
}
ha_call() { # $1=session
  curl -s -D "$HA_HEADERS" -X POST "$LB/mcp" -H 'Content-Type: application/json' -H "Mcp-Session-Id: $1" \
    -d '{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"ha-mcp__echo","arguments":{"message":"ha"}}}'
}
ha_text() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("result",{}).get("content",[{}])[0].get("text", d.get("error",{}).get("message","")))'; }

ha_init
S0=$HA_SID
OWNER0=$HA_OWNER
for _ in 1 2 3 4 5; do
  body=$(ha_call "$S0")
  text=$(echo "$body" | ha_text)
  case "$text" in echo:*ha1|echo:*ha2) ;; *) fail "HA tools/call = $text";; esac
  now=$(grep -i '^x-gateway-instance:' "$HA_HEADERS" | tr -d '\r' | awk '{print $2}')
  [ "$now" = "$OWNER0" ] || fail "sticky owner changed: $OWNER0 -> $now"
done
# 全局目录：两个网关都必须看到同一会话及 owner。
for endpoint in "$GW" "http://127.0.0.1:18081"; do
  curl -sf "$endpoint/_console/api/sessions" | python3 -c 'import json,sys; ss=json.load(sys.stdin); assert any(s["id"]=="'$S0'" and s.get("ownerInstance")=="'$OWNER0'" for s in ss), ss' || fail "global session directory missing $S0 at $endpoint"
done

# 多个会话可分散到不同上游实例；每个会话首次文本用于后续重绑定检查。
S_HA1=""; S_HA2=""; SEEN1=0; SEEN2=0
for _ in $(seq 1 20); do
  ha_init
  text=$(ha_call "$HA_SID" | ha_text)
  case "$text" in
    *ha1) SEEN1=1; S_HA1=$HA_SID;;
    *ha2) SEEN2=1; S_HA2=$HA_SID;;
    *) fail "unexpected HA instance text: $text";;
  esac
done
[ "$SEEN1$SEEN2" = "11" ] || fail "upstream instances not distributed: ha1=$SEEN1 ha2=$SEEN2"

step "MCP 实例摘除后只重绑定受影响会话"
kill -TERM "$HA1_PID"; kill "$HB_HA1" 2>/dev/null || true
# 等待注册表只剩 ha2，防止心跳续约掩盖摘除。
for _ in $(seq 1 20); do
  count=$(curl -sf "$GW/_console/api/servers" | python3 -c 'import json,sys; ss=json.load(sys.stdin); print(len(next((s["instances"] for s in ss if s["name"]=="ha-mcp"), [])))' 2>/dev/null || echo -1)
  [ "$count" = "1" ] && break
  sleep 0.5
done
[ "$count" = "1" ] || fail "ha-mcp instances after ha1 stop = $count"
if [ -n "$S_HA1" ]; then
  recovered=0
  for _ in $(seq 1 10); do
    text=$(ha_call "$S_HA1" | ha_text)
    if [ "$text" = "echo: haha2" ]; then recovered=1; break; fi
    sleep 0.2
  done
  [ "$recovered" = "1" ] || fail "session bound to ha1 did not rebind to ha2"
fi

step "按会话 ID 踢除复用粘性路由"
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$LB/_console/api/sessions/$S0" -H "Mcp-Session-Id: $S0")
[ "$code" = "200" ] || fail "sticky kick: HTTP $code"
for endpoint in "$GW" "http://127.0.0.1:18081"; do
  curl -sf "$endpoint/_console/api/sessions" | python3 -c 'import json,sys; assert not any(s["id"]=="'$S0'" for s in json.load(sys.stdin))' || fail "kicked session remains at $endpoint"
done

step "网关 owner 退出后会话重建"
# initialize 无会话时测试 LB 会分散；找到一个 owner=B 的会话。
OWNER_B_SID=""
for _ in $(seq 1 10); do
  ha_init
  case "$HA_OWNER" in *:18081) OWNER_B_SID=$HA_SID; break;; esac
done
[ -n "$OWNER_B_SID" ] || fail "no session assigned to gateway B"
kill -TERM "$GW_B_PID"
# 旧会话已随 owner 失效；重新 initialize 后由 A 接管。
ha_call "$OWNER_B_SID" >/dev/null || true
ha_init
[ -n "$HA_SID" ] || fail "re-initialize after gateway stop failed"
text=$(ha_call "$HA_SID" | ha_text)
case "$text" in *ha2) ;; *) fail "call after gateway owner recovery = $text";; esac

step "lease 到期自动摘除（demo1 无心跳，demo2 心跳保活，TTL=4s）"
# demo2 每 2s 心跳一次保持注册；demo1 不续约，应在 4s 后被摘除。
(
  while true; do
    curl -s -o /dev/null -X POST "$GW/_admin/mcp-servers/demo2/heartbeat" \
      -H "X-Register-Token: $TOKEN" -d '{"name":"demo2","instanceId":"demo2-i1","url":"http://127.0.0.1:18102"}'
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
