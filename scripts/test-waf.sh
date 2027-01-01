#!/bin/sh
# 只挂载测试二进制，不映射面板数据、宿主端口或 Docker 套接字。
set -eu
cd "$(dirname "$0")/.."
image=${WAF_TEST_IMAGE:-}
if [ -z "$image" ]; then
    image=$(docker build --quiet --target waf-runtime .)
fi
arch=$(docker image inspect --format '{{.Architecture}}' "$image" | tr -d '\r')
work=$(mktemp -d)
trap 'rm -f "$work/waf.test"; rmdir "$work"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -C backend -tags waf_nginx -c -o "$work/waf.test" ./internal/edgewaf
mount=$work
if command -v cygpath >/dev/null 2>&1; then mount=$(cygpath -m "$work"); fi
soak=${WAF_SOAK_SECONDS:-0}
case $soak in ''|*[!0-9]*) exit 2;; esac
MSYS_NO_PATHCONV=1 docker run --rm --network none -e "WAF_SOAK_SECONDS=$soak" --mount "type=bind,source=$mount,target=/tests,readonly" \
    "$image" /tests/waf.test -test.v -test.timeout="$((300+soak))s" -test.run '^TestNginxInline$'
