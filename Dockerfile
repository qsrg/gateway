# ---- 前端构建 ----
FROM node:22-alpine AS frontend
WORKDIR /app/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# ---- Go 构建 ----
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
# 根模块通过本地 replace 引用独立 apireg 子模块，下载依赖前必须提供其 go.mod。
COPY pkg/apireg/go.mod pkg/apireg/go.sum ./pkg/apireg/
RUN go mod download
COPY . .
# 用刚构建的前端产物覆盖（本地 dist 也入库，此处保证镜像内是最新构建）
COPY --from=frontend /app/internal/console/dist ./internal/console/dist
RUN CGO_ENABLED=0 go build -o /gateway .

# ---- 运行时 ----
FROM alpine:3.21
RUN apk add --no-cache ca-certificates
WORKDIR /app
COPY --from=builder /gateway ./gateway
# 不内置开发配置（127.0.0.1 的 etcd/MySQL 在容器内无意义，评审 #10）。
# 示例仅供参考；运行时挂载自己的配置：
#   docker run -p 8080:8080 \
#     -v $PWD/etc:/app/etc -v $PWD/routes.yaml:/app/routes.yaml gateway:latest
COPY etc/gateway.yaml /app/etc/gateway.example.yaml
COPY routes.yaml /app/routes.example.yaml
EXPOSE 8080
ENTRYPOINT ["./gateway"]
