# syntax=docker/dockerfile:1
# ========= 阶段 1：前端构建（固定构建机原生平台；产物为静态文件与架构无关，amd64/arm64 共用一份） =========
FROM --platform=$BUILDPLATFORM node:22-alpine AS fe
WORKDIR /fe
COPY frontend/package.json frontend/package-lock.json* ./
RUN npm install --no-audit --no-fund
COPY frontend/ ./
# 世界地图数据（构建时下载，产物随镜像分发）
RUN mkdir -p public/map && \
    (curl -sL -o public/map/world.json https://testingcf.jsdelivr.net/npm/echarts@4.9.0/map/json/world.json || \
     curl -sL -o public/map/world.json https://unpkg.com/echarts@4.9.0/map/json/world.json || true)
RUN [ -f public/map/world.json ] || echo '{"type":"FeatureCollection","features":[]}' > public/map/world.json
# 输出到后端 embed 目录
RUN npx vue-tsc -b || true && npx vite build --outDir /fe/dist

# ========= 阶段 1b：全平台主机 Agent（构建期嵌入面板，运行时零 GitHub 依赖） =========
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS agents
ARG VERSION=dev
ARG GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct
WORKDIR /src
ENV CGO_ENABLED=0
ENV GOPROXY=${GOPROXY}
COPY backend/go.mod backend/go.sum ./
COPY backend/ ./
COPY scripts/build-agents.sh ./scripts/build-agents.sh
# 不预下载全部后端模块：Agent 不依赖 GORM/sqlite 等面板侧大依赖，
# go build 只拉取 cmd/zjagent 实际需要的模块，构建更快也更稳。
RUN sh ./scripts/build-agents.sh "$VERSION"

# ========= 阶段 2：后端构建（原生平台交叉编译，CGO 关闭纯静态，不走 QEMU） =========
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS be
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64}
COPY backend/go.mod backend/go.sum ./
ARG GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
RUN go mod download
COPY backend/ ./
# 用前端产物覆盖占位 dist（跨阶段必须用 COPY --from，RUN 内看不到 fe 阶段文件）
RUN rm -rf internal/http/dist
COPY --from=fe /fe/dist ./internal/http/dist
# 全平台 Agent 压缩包由 agents 阶段生成；面板 go:embed 后单二进制自带分发能力。
COPY --from=agents /src/internal/agentbin/bin ./internal/agentbin/bin
ARG VERSION=dev
RUN go build -ldflags "-s -w -X zjpanel/backend/internal/buildinfo.Version=${VERSION}" -o /out/zjpanel ./cmd/zjpanel

# ========= 阶段 3：运行层（nginx + 面板 + docker cli，单容器） =========
FROM alpine:3.20
# git 供 Webhooks 插件在容器内执行 git pull 部署；nftables 供前置云防火墙（host 网络下操作宿主 netns）；
# chromium 供内置「浏览器」插件拉起无头浏览器（运行在面板容器内，不依赖外部浏览器）；
# font-noto-cjk 保证中文网页截图与渲染不出现豆腐块。
RUN apk add --no-cache nginx docker-cli docker-cli-compose bash curl git nftables ca-certificates tzdata s6-overlay chromium font-noto-cjk fontconfig 2>/dev/null || \
    apk add --no-cache nginx docker-cli docker-cli-compose bash curl git nftables ca-certificates tzdata chromium font-noto-cjk fontconfig
# 预生成字体缓存，避免首次截图时 Chromium 现扫字体目录。
RUN fc-cache -f >/dev/null 2>&1 || true
# CDN 后站点依赖真实 IP 还原：构建期确认 nginx 带 http_realip_module（Alpine 官方包已内置）。
# 缺了它安全策略会跳过 set_real_ip_from（日志/geo 只能看到 CDN 节点地址），这里直接让镜像构建失败。
RUN nginx -V 2>&1 | grep -q 'with-http_realip_module' || \
    (echo "ERROR: 当前 nginx 包未编译 http_realip_module，CDN 后站点无法还原真实 IP" >&2; exit 1)
ENV TZ=Asia/Shanghai
COPY --from=be /out/zjpanel /app/zjpanel
COPY deploy/entrypoint.sh /app/entrypoint.sh
COPY deploy/nginx-defaults/ /app/nginx-defaults/
COPY backend/plugins/notifywebhook/ /app/plugin-examples/notifywebhook/
# 内置插件前端资产（/plugin-assets/<id>/ 从此读取）
COPY plugin-assets/ /app/plugin-assets/
RUN chmod +x /app/entrypoint.sh /app/zjpanel && \
    mkdir -p /etc/nginx/sites-available /etc/nginx/sites-enabled /etc/nginx/conf.d /var/log/nginx /usr/share/nginx/html /data /compose
EXPOSE 80 443 9000
ENTRYPOINT ["/app/entrypoint.sh"]
CMD ["nginx", "-g", "daemon off;"]
