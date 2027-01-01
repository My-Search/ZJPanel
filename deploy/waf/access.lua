-- Nginx 根据当前版本的站点、方法、路径分流；关闭的请求连正文都不读取。
if ngx.is_subrequest then return end
local policy = ngx.var.zjp_waf_policy
if not policy then return end
local mode, limit = policy:match('^(%a+):(%d+)')
if mode == 'off' then return end
local function unavailable()
    ngx.log(ngx.ERR, 'WAF decision unavailable')
    if mode ~= 'observe' and mode ~= 'open' then return ngx.exit(503) end
end
if not mode then return unavailable() end
local cap = tonumber(limit)
local headers, err = ngx.req.get_headers(512, true)
local size = tonumber(ngx.var.content_length)
local proto = ngx.req.http_version()
local te = ngx.var.http_transfer_encoding
local has_body = (size and size > 0) or (te and te ~= '')
local partial = err ~= nil or (size and size > cap)
local method = ngx.req.get_method()
local skipped, data, file = false, '', nil
-- 无长度 H2 的 DATA 已由 zjp_waf_preread 缓冲。此时 $content_length 是实收长度，
-- $http_content_length 仍是原始头；空流不调用任何正文接口。
if (has_body or (proto == 2 and not ngx.var.http_content_length)) and not partial then
    local preread = proto == 2 and not ngx.var.http_content_length
    local ok = preread or pcall(ngx.req.read_body)
    if not ok then
        skipped = true
        ngx.log(ngx.WARN, 'WAF body read unavailable')
    else
        local path
        if preread then
            data = ngx.var.request_body or ''
            path = ngx.var.request_body_file
        else
            data = ngx.req.get_body_data() or ''
            path = ngx.req.get_body_file()
        end
        if path and #data == 0 then
            file = io.open(path, 'rb')
            if file then
                local actual = file:seek('end')
                if not actual or actual > cap or (size and size ~= actual) or not file:seek('set') then
                    file:close()
                    file = nil
                end
                size = actual
            end
            if not file then partial = true end
        elseif #data > cap or (size and #data ~= size) then
            partial = true
        end
    end
end
if partial then data = '' end
-- 只上报 Nginx 是否实际改写了来源，不把反代链或原始连接地址另存到事件中。
local peer, client = ngx.var.realip_remote_addr, ngx.var.remote_addr
local meta = ngx.encode_args({
    ip = client, peer = peer, rewritten = peer and peer ~= client and '1' or '0',
    port = ngx.var.remote_port, host = ngx.var.http_host,
    server = ngx.var.server_addr, serverPort = ngx.var.server_port, site = ngx.var.server_name,
    uri = ngx.var.request_uri, path = ngx.var.uri, protocol = ngx.var.server_protocol,
    method = method, skipped = skipped and '1' or '0', scheme = ngx.var.scheme, rid = ngx.var.request_id, partial = partial and '1' or '0', size = file and size or #data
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
local scan, length, types = reply:match('^scan (%a+) (%d+) (%S+)$')
if scan then
    ngx.ctx.zjp_scan = {headers=scan == 'true', limit=tonumber(length), types=','..types..',', size=0, parts={},
        meta={ip=client, site=ngx.var.server_name, method=method, path=ngx.var.uri, rid=ngx.var.request_id}}
    return
end
local solved = reply:match('^verified (%x+)$')
if solved then
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Set-Cookie'] = 'zjp_captcha=' .. solved .. '; Path=/; HttpOnly; SameSite=Strict; Max-Age=300' .. (ngx.var.scheme == 'https' and '; Secure' or '')
    return ngx.exit(204)
end
if reply == 'invalid' then return ngx.exit(403) end
local browser = reply:match('^verified%-browser (%x+)$')
if browser then
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Set-Cookie'] = 'zjp_verified=' .. browser .. '; Path=/; HttpOnly; SameSite=Strict; Max-Age=300' .. (ngx.var.scheme == 'https' and '; Secure' or '')
    return ngx.exit(204)
end
local receipt, token, image = reply:match('^captcha (%w+) (%w+):([%w+/=]+)$')
if receipt and mode ~= 'observe' then
    ngx.ctx.zjp_receipt = receipt
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Content-Type'] = 'text/html; charset=utf-8'
    ngx.header['Referrer-Policy'] = 'no-referrer'
    ngx.status = 429
    ngx.say([[<!doctype html><meta name="viewport" content="width=device-width"><title>Verify</title>
    <form style="max-width:320px;margin:15vh auto;text-align:center;font:18px system-ui"><p>请输入图片中的数字 / Enter the digits</p>
    <img alt="验证码 / Verification" src="data:image/png;base64,]] .. image .. [["><p><input autocomplete="off" required inputmode="numeric" pattern="[0-9]{6}" maxlength="6" aria-label="验证码 / Verification" autofocus></p>
    <button>验证 / Verify</button></form><script>document.querySelector('form').onsubmit=async function(e){e.preventDefault();this.querySelector('button').disabled=true;
    try{await fetch(location.href,{headers:{'X-Zjp-Captcha':']] .. token .. [[:'+this.querySelector('input').value},cache:'no-store',redirect:'error'})}finally{location.reload()}}</script>]])
    return ngx.exit(ngx.HTTP_OK)
end
local status, id, proof = reply:match('^(%d+) *([%w]*) *([%x]*)$')
status = tonumber(status)
if status == 0 or mode == 'observe' then return end
if status ~= 403 and status ~= 413 and status ~= 429 and status ~= 503 then return unavailable() end
if status == 429 then ngx.header['Retry-After'] = '1' end
ngx.ctx.zjp_receipt = id
if proof ~= '' then
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Content-Type'] = 'text/html; charset=utf-8'
    ngx.status = status
    -- 浏览器先完成 16 位工作量证明，交互只在无脚本时兜底；证明只绑定当前客户端，不反射请求内容。
    ngx.say([[<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Verify</title><p style="font:16px system-ui;text-align:center;margin:15vh auto">正在验证浏览器… / Verifying…</p><script>(function(){var t=']] .. proof .. [[';function h(s){var x=2166136261;for(var i=0;i<s.length;i++){x^=s.charCodeAt(i);x=Math.imul(x,16777619)>>>0}return x>>>0}var i=0;while((h(t+':'+i)&65535)!==0)i++;fetch(location.href,{headers:{'X-Zjp-Challenge':t+':'+i},cache:'no-store',redirect:'error'}).finally(function(){location.reload()})})()</script>]])
    return ngx.exit(ngx.HTTP_OK)
end
return ngx.exit(status)
