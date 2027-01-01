# syntax=docker/dockerfile:1
# ========= 阶段 1：前端构建（固定构建机原生平台；产物为静态文件与架构无关，amd64/arm64 共用一份） =========
FROM --platform=$BUILDPLATFORM node:22-alpine AS fe
WORKDIR /fe
# 不带通配符：package-lock.json 是 tracked 文件（必然存在），通配符会让「lockfile 被误改名」
# 从「COPY 立即失败（定位明确）」退化为「npm ci 稍后失败（间接）」。npm ci 本身也取消了
# 「无 lockfile 也能构建」的能力，因此 * 现在只起误导作用。
COPY frontend/package.json frontend/package-lock.json ./
# 用 npm ci 而非 npm install：仓库有 package-lock.json，install 会重算依赖树导致构建不可复现
RUN npm ci --no-audit --no-fund
# frontend/public/map/world.json 由本行带入（已入库，1,010,239 字节 / 217 features）。
# 注意：.dockerignore 未排除 frontend/public/，这是有意的；若在此排除或删掉本行，
# world.json 会缺失 → 下一行校验直接失败（而不是兜底成空壳）。
COPY frontend/ ./
# 世界地图数据由仓库直接提供，构建期不联网。
# 曾经此处用 curl 从 CDN 覆盖该文件：① 无 -f，CDN 返回 404 时 exit=0，会把错误页写进文件；
# ② 传输中途断开（exit 18）会把已存在的文件截断；③ 末尾 || true 吞掉失败，随后兜底只判
# 「文件存在」不判「内容完整」——残缺/空壳进镜像，而 docker build、go build、HTTP
# 与 MIME 全部正常，只有地图渲染不出来。故删除下载段，改为使用已入库的那份。
#
# ⚠️ 这里【必须】是硬门禁，禁止改回 `|| echo '{...}' > public/map/world.json` 之类的兜底：
# 兜底会让「仓库文件被弄坏 / 被 .dockerignore 排除」以「构建成功 + 地图空白」的形式静默
# 通过，而 CI 的四条断言验的是宿主机 dist、不是镜像内容，拦不住镜像里的这份。判据与
# verify.yml、release.yml 共用 frontend/scripts/assert-map.mjs（single source of truth）。
RUN node ./scripts/assert-map.mjs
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
# 精确检测依赖的 libinjection-go 许可随二进制分发。
RUN set -eu; mkdir -p /out/licenses/waf; \
    libinjection=$(go list -m -f '{{.Dir}}' github.com/corazawaf/libinjection-go); \
    cp "$libinjection/LICENSE" /out/licenses/waf/libinjection.txt
COPY backend/ ./
# 用前端产物覆盖占位 dist（跨阶段必须用 COPY --from，RUN 内看不到 fe 阶段文件）
RUN rm -rf internal/http/dist
COPY --from=fe /fe/dist ./internal/http/dist
# 全平台 Agent 压缩包由 agents 阶段生成；面板 go:embed 后单二进制自带分发能力。
COPY --from=agents /src/internal/agentbin/bin ./internal/agentbin/bin
ARG VERSION=dev
RUN go build -ldflags "-s -w -X zjpanel/backend/internal/buildinfo.Version=${VERSION}" -o /out/zjpanel ./cmd/zjpanel

# 与 Alpine 3.20 的 Nginx ABI 一致。只编译 HTTP/2 预读模块，编译工具不进入运行镜像。
FROM alpine:3.20 AS waf-module
RUN apk add --no-cache build-base linux-headers openssl-dev pcre-dev zlib-dev curl
WORKDIR /build
RUN curl -fsSL --retry 3 https://nginx.org/download/nginx-1.26.3.tar.gz -o nginx.tar.gz && \
    printf '%s  nginx.tar.gz\n' 69ee2b237744036e61d24b836668aad3040dda461fe6f570f1787eab570c75aa | sha256sum -c - && \
    tar xzf nginx.tar.gz --strip-components=1
COPY deploy/waf-module/ /module/
RUN ./configure --with-threads --with-file-aio --without-pcre2 --with-http_ssl_module \
    --with-http_v2_module --with-http_realip_module --with-http_addition_module \
    --with-http_sub_module --with-http_dav_module --with-http_flv_module \
    --with-http_mp4_module --with-http_gunzip_module --with-http_gzip_static_module \
    --with-http_auth_request_module --with-http_random_index_module \
    --with-http_secure_link_module --with-http_degradation_module \
    --with-http_slice_module --with-http_stub_status_module --with-mail=dynamic \
    --with-mail_ssl_module --with-stream=dynamic --with-stream_ssl_module \
    --with-stream_realip_module --with-stream_ssl_preread_module \
    --with-cc-opt=-DNGX_HTTP_HEADERS=1 \
    --add-dynamic-module=/module && make modules

# 联测与最终镜像共用同一份 Nginx、模块、挂载前默认配置及 Lua 接入代码。
FROM alpine:3.20 AS waf-runtime
RUN apk add --no-cache nginx nginx-mod-http-lua
COPY deploy/waf/ /app/waf/
COPY --from=waf-module /build/objs/ngx_http_zjp_body_module.so /app/waf/
COPY deploy/nginx-defaults/ /app/nginx-defaults/
ENV ZJPANEL_NGINX_BIN=/app/waf/nginx ZJPANEL_WAF_SOCKET=/run/zjp-waf/worker.sock
# 保留发行版样例，但不让它遮住入口脚本的首次初始化，或二次加载 modules/*.conf。
RUN chmod +x /app/waf/nginx && cp /etc/nginx/mime.types /app/nginx-defaults/ && \
    mv /etc/nginx/nginx.conf /app/nginx-defaults/alpine.conf && \
    /app/waf/nginx -t -c /app/nginx-defaults/nginx.conf

# ========= 阶段 3：运行层（nginx + 面板 + docker cli，单容器） =========
FROM waf-runtime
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
COPY --from=be /out/licenses/ /app/licenses/
COPY deploy/entrypoint.sh /app/entrypoint.sh
COPY backend/plugins/notifywebhook/ /app/plugin-examples/notifywebhook/
# 内置插件前端资产（/plugin-assets/<id>/ 从此读取）
COPY plugin-assets/ /app/plugin-assets/
RUN chmod +x /app/entrypoint.sh /app/zjpanel && \
    mkdir -p /etc/nginx/sites-available /etc/nginx/sites-enabled /etc/nginx/conf.d /var/log/nginx /usr/share/nginx/html /data /compose
EXPOSE 80 443 9000
ENTRYPOINT ["/app/entrypoint.sh"]
CMD ["nginx", "-g", "daemon off;"]
