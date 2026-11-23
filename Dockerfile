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
COPY etc/gateway.yaml routes.yaml ./
EXPOSE 8080
ENTRYPOINT ["./gateway", "-f", "gateway.yaml"]
