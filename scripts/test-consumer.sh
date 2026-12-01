#!/usr/bin/env bash
# 验证独立业务模块引入 apireg 后不会继承网关的 go-zero/clientv3 版本。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
TMP=$(mktemp -d /tmp/gateway-apireg-consumer.XXXXXX)
trap 'rm -rf "$TMP"' EXIT
cd "$TMP"

GOWORK=off go mod init example.com/client >/dev/null
cat > client.go <<'EOF'
package client

import (
	_ "github.com/qsrg/gateway/pkg/apireg"
	_ "github.com/zeromicro/go-zero/core/logx"
)
EOF
GOWORK=off go mod edit -require=github.com/qsrg/gateway/pkg/apireg@v0.1.0 -replace="github.com/qsrg/gateway/pkg/apireg=$ROOT/pkg/apireg"
GOWORK=off go mod edit -require=github.com/zeromicro/go-zero@v1.10.3
GOWORK=off go mod tidy
GOWORK=off go build ./...

ZERO=$(GOWORK=off go list -m -f '{{.Version}}' github.com/zeromicro/go-zero)
ETCD=$(GOWORK=off go list -m -f '{{.Version}}' go.etcd.io/etcd/client/v3)
[ "$ZERO" = "v1.10.3" ] || { echo "go-zero upgraded unexpectedly: $ZERO" >&2; exit 1; }
case "$ETCD" in
  v3.5.*) ;;
  *) echo "etcd client upgraded unexpectedly: $ETCD" >&2; exit 1 ;;
esac
echo "consumer dependency isolation PASS (go-zero $ZERO, etcd client $ETCD)"
