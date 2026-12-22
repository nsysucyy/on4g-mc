#!/usr/bin/env bash
# 測試、編譯，然後裝到 NUC（要先能 ssh nucroot）。玩家會斷線一次（mc-router 重啟），伺服器本身不會重開。
set -euo pipefail
cd "$(dirname "$0")"
go vet ./... && go test ./...
rm -rf bin && CGO_ENABLED=0 go build -trimpath -ldflags=-s -o bin/ ./cmd/...
tar cf - bin deploy tests/isolation.sh | ssh nucroot 'd=$(mktemp -d) && cd $d && tar xf - && deploy/install.sh; r=$?; rm -rf "$d"; exit $r'
