#!/bin/sh
# статический arm64-бинарник под колонку
set -e
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/capsula-proxy-arm64 ./cmd/capsula-proxy
ls -lh bin/capsula-proxy-arm64
file bin/capsula-proxy-arm64 2>/dev/null || true
