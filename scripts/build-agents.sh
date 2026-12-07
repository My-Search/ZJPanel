#!/usr/bin/env bash
# 构建全平台 zjagent 并压缩进面板 embed 目录。
# 用法: scripts/build-agents.sh [版本] [--dev]
#   --dev 额外把未压缩二进制复制到 backend/dev-data/agent，供 go run 本地面板回退使用。
set -euo pipefail

VERSION="${1:-dev}"
DEV="${2:-}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [ -f "$ROOT/backend/go.mod" ]; then
  cd "$ROOT/backend"
else
  # Docker agents stage 把 backend 内容直接放在 /src
  cd "$ROOT"
fi

OUT="internal/agentbin/bin"
mkdir -p "$OUT"
rm -f "$OUT"/zjagent-*.gz
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

TARGETS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64"

for target in $TARGETS; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  [ "$os" = "windows" ] && ext=".exe"
  name="zjagent-${os}-${arch}${ext}"
  echo "[build-agents] $name"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -trimpath -buildvcs=false \
    -ldflags "-s -w -X zjpanel/backend/internal/buildinfo.Version=${VERSION}" \
    -o "$TMP/$name" ./cmd/zjagent
  gzip -9 -n -c "$TMP/$name" > "$OUT/$name.gz"
done

if [ "$DEV" = "--dev" ]; then
  mkdir -p dev-data/agent
  for f in "$TMP"/zjagent-*; do
    cp "$f" dev-data/agent/"$(basename "$f")"
  done
  echo "[build-agents] 已复制未压缩二进制到 backend/dev-data/agent"
fi

echo "[build-agents] 完成：$(ls "$OUT"/*.gz | wc -l) 个平台，输出 $OUT"