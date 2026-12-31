#!/bin/sh
# ZJPanel 单容器入口：初始化 nginx 配置 → 启动 nginx → 启动面板（前台）
set -e

NGINX_PREFIX="${ZJPANEL_NGINX_PREFIX:-/etc/nginx}"
HTML_DIR="${ZJPANEL_NGINX_HTML:-/usr/share/nginx/html}"
LOG_DIR="${ZJPANEL_NGINX_LOGS:-/var/log/nginx}"

# ---- 首次启动：写入默认 nginx.conf / 默认站点 / 默认页 ----
if [ ! -f "$NGINX_PREFIX/nginx.conf" ]; then
  echo "[entrypoint] 初始化 nginx.conf ..."
  mkdir -p "$NGINX_PREFIX/sites-available" "$NGINX_PREFIX/sites-enabled" "$NGINX_PREFIX/conf.d" \
           "$NGINX_PREFIX/ssl" "$LOG_DIR" "$HTML_DIR"
  # 宿主机空目录挂载会遮住 APK 安装的 mime.types。
  [ -f "$NGINX_PREFIX/mime.types" ] || cp /app/nginx-defaults/mime.types "$NGINX_PREFIX/mime.types"
  cp /app/nginx-defaults/nginx.conf "$NGINX_PREFIX/nginx.conf"
  cp /app/nginx-defaults/conf.d/default.conf "$NGINX_PREFIX/conf.d/default.conf"
  # 默认页由面板（site.EnsureDefaults）补齐；这里先放占位
  [ -f "$HTML_DIR/index.html" ] || cp /app/nginx-defaults/html/index.html "$HTML_DIR/index.html"
  [ -f "$HTML_DIR/404.html" ] || cp /app/nginx-defaults/html/404.html "$HTML_DIR/404.html"
  [ -f "$HTML_DIR/50x.html" ] || cp /app/nginx-defaults/html/50x.html "$HTML_DIR/50x.html"
fi

# 判定进程与面板隔离。不向网络开放监听端口，进程异常退出时自动拉起。
NGINX_BIN="${ZJPANEL_NGINX_BIN:-nginx}"
if [ -n "${ZJPANEL_WAF_SOCKET:-}" ]; then
  # 持久化的版本探针在 nginx -t 时就需要此目录，不能等 worker 异步创建。
  mkdir -p -m 700 "$(dirname "$ZJPANEL_WAF_SOCKET")"
  # docker restart 会保留容器 /run：上次 nginx 绑定的策略/探针套接字还在，
  # 不清理会导致 nginx bind 报 Address in use 而反复启动失败。worker.sock 由 worker 管理。
  rm -f "${ZJPANEL_WAF_SOCKET}.policy" "${ZJPANEL_WAF_SOCKET}.probe"
  if [ -f "${ZJPANEL_DATA:-/data}/waf/edge.db" ]; then
    # 恢复中断的发布必须早于 nginx -t；事件库故障不能阻止原有有效配置启动。
    /app/zjpanel waf-restore || echo '[entrypoint] 无法确认 WAF 发布状态，保留磁盘配置'
  fi
  (
    while true; do
      /app/zjpanel waf-worker || echo '[entrypoint] WAF worker 已退出'
      sleep 2
    done
  ) &
fi

# ---- 启动 nginx（后台，daemon off 由 s6/手动管理） ----
echo "[entrypoint] 启动 nginx ..."
"$NGINX_BIN" -t && "$NGINX_BIN" || { echo "[entrypoint] nginx 启动失败"; exit 1; }

# nginx 挂掉时拉起（简单守护）
(
  while true; do
    sleep 5
    pidof nginx >/dev/null 2>&1 || { echo "[entrypoint] nginx 退出，重新拉起"; "$NGINX_BIN"; }
  done
) &

# ---- 启动面板（前台） ----
echo "[entrypoint] 启动 ZJPanel ..."
exec /app/zjpanel
