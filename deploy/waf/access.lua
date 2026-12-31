-- Nginx 根据当前版本的站点、方法、路径分流；关闭的请求连正文都不读取。
if ngx.is_subrequest then return end
local policy = ngx.var.zjp_waf_policy
if not policy then return end
local mode, limit = policy:match('^(%a+):(%d+)$')
if mode == 'off' then return end
local function unavailable()
    ngx.log(ngx.ERR, 'WAF decision unavailable')
    if mode ~= 'observe' then return ngx.exit(503) end
end
if not mode then return unavailable() end
local cap = tonumber(limit)
local headers, err = ngx.req.get_headers(512, true)
local size = tonumber(ngx.var.content_length)
local proto = ngx.req.http_version()
local te = ngx.var.http_transfer_encoding
local has_body = (size and size > 0) or (te and te ~= '')
local partial = err ~= nil or (size and size > cap)
local data = ''
local file
if has_body and not partial then
    -- OpenResty 的 ngx.req.read_body 不支持没有 Content-Length 的 HTTP/2 请求，
    -- 直接调用会抛错导致 500。此类请求跳过正文检查，仍按 URL/头部规则判定。
    if proto >= 2 and not (size and size > 0) then
        ngx.log(ngx.WARN, 'WAF skipped body: HTTP/2 request without Content-Length')
    else
        -- 客户端上传由 Nginx 缓冲，完成后才连接 worker，避免慢请求占用判定槽位。
        local ok, readErr = pcall(ngx.req.read_body)
        if not ok then
            ngx.log(ngx.ERR, 'WAF read_body failed: ', readErr)
        else
            data = ngx.req.get_body_data()
            local path = ngx.req.get_body_file()
            if not data and path then
                file = io.open(path, 'rb')
                if file then
                    size = file:seek('end')
                    if not size or size > cap or not file:seek('set') then file:close(); file = nil end
                end
                if not file then partial = true end
            elseif not data then
                data = ''
            end
            if data and (#data > cap or (size and #data ~= size)) then partial = true end
        end
    end
end
if partial then data = '' end
local meta = ngx.encode_args({
    ip = ngx.var.remote_addr, port = ngx.var.remote_port, host = ngx.var.http_host,
    server = ngx.var.server_addr, serverPort = ngx.var.server_port, site = ngx.var.server_name,
    uri = ngx.var.request_uri, path = ngx.var.uri, protocol = ngx.var.server_protocol,
    method = ngx.req.get_method(), partial = partial and '1' or '0', size = file and size or #data
})
local sock = ngx.socket.tcp()
sock:settimeout(2500)
local function check()
    if not sock:connect('unix:' .. ngx.var.zjp_waf_socket) then return end
    if not sock:send({'check ', ngx.var.zjp_waf_revision, ' ', meta, '\t', ngx.encode_args(headers), '\n'}) then return end
    if file then
        -- 分块复制已由 Nginx 落盘的正文，不在 Lua 堆中保留第二份完整上传。
        local left = size
        while left > 0 do
            local chunk = file:read(math.min(left, 65536))
            if not chunk or #chunk == 0 or not sock:send(chunk) then return end
            left = left - #chunk
        end
    elseif #data > 0 and not sock:send(data) then return end
    return sock:receive('*l')
end
local reply = check()
if file then file:close() end
sock:close()
if not reply then return unavailable() end
local status, id, proof = reply:match('^(%d+) *([%w]*) *([%x]*)$')
status = tonumber(status)
if status == 0 or mode == 'observe' then return end
if status ~= 403 and status ~= 413 and status ~= 429 then return unavailable() end
ngx.ctx.zjp_receipt = id
if proof ~= '' then
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Content-Type'] = 'text/html; charset=utf-8'
    ngx.status = status
    -- 验证只在用户点击后设置短期、绑定客户端的证明，页面不反射任何请求内容。
    ngx.say([[<!doctype html><meta charset="utf-8"><button id="go" aria-label="Continue">&#x27A1;</button><script>document.getElementById('go').onclick=function(){document.cookie='zjp_verified=]] .. proof .. [[; Path=/; SameSite=Strict; Max-Age=300'+(location.protocol==='https:'?'; Secure':'');location.reload()}</script>]])
    return ngx.exit(ngx.HTTP_OK)
end
return ngx.exit(status)
