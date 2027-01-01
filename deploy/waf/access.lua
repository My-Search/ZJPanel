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

-- 验证页完全自包含，不请求外部资源；文案只使用受控静态文本，不反射请求内容。
local PAGE_LOGO = [==[<svg viewBox="0 0 64 64" width="34" height="34" aria-hidden="true" focusable="false"><defs><linearGradient id="zjp-bg" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#1e40af"/><stop offset=".52" stop-color="#2563eb"/><stop offset="1" stop-color="#0ea5e9"/></linearGradient><linearGradient id="zjp-mark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff"/><stop offset="1" stop-color="#dbeafe"/></linearGradient><linearGradient id="zjp-gloss" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff" stop-opacity=".22"/><stop offset="1" stop-color="#fff" stop-opacity="0"/></linearGradient></defs><rect x="2" y="2" width="60" height="60" rx="15" fill="url(#zjp-bg)"/><rect x="2" y="2" width="60" height="60" rx="15" fill="url(#zjp-gloss)"/><rect x="2" y="2" width="60" height="60" rx="15" fill="none" stroke="rgba(255,255,255,.28)" stroke-width="1.4"/><path d="M19 21H45L19 43H45" fill="none" stroke="url(#zjp-mark)" stroke-width="7.5" stroke-linecap="round" stroke-linejoin="round"/></svg>]==]
local PAGE_ICON = 'data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHdpZHRoPSI2NCIgaGVpZ2h0PSI2NCIgdmlld0JveD0iMCAwIDY0IDY0Ij4NCiAgPGRlZnM+DQogICAgPGxpbmVhckdyYWRpZW50IGlkPSJ6anAtYmciIHgxPSIwIiB5MT0iMCIgeDI9IjEiIHkyPSIxIj4NCiAgICAgIDxzdG9wIG9mZnNldD0iMC4wIiBzdG9wLWNvbG9yPSIjMWU0MGFmIi8+DQogICAgICA8c3RvcCBvZmZzZXQ9IjAuNTIiIHN0b3AtY29sb3I9IiMyNTYzZWIiLz4NCiAgICAgIDxzdG9wIG9mZnNldD0iMS4wIiBzdG9wLWNvbG9yPSIjMGVhNWU5Ii8+DQogICAgPC9saW5lYXJHcmFkaWVudD4NCiAgICA8bGluZWFyR3JhZGllbnQgaWQ9InpqcC1tYXJrIiB4MT0iMCIgeTE9IjAiIHgyPSIwIiB5Mj0iMSI+DQogICAgICA8c3RvcCBvZmZzZXQ9IjAiIHN0b3AtY29sb3I9IiNmZmZmZmYiLz4NCiAgICAgIDxzdG9wIG9mZnNldD0iMSIgc3RvcC1jb2xvcj0iI2RiZWFmZSIvPg0KICAgIDwvbGluZWFyR3JhZGllbnQ+DQogICAgPGxpbmVhckdyYWRpZW50IGlkPSJ6anAtZ2xvc3MiIHgxPSIwIiB5MT0iMCIgeDI9IjAiIHkyPSIxIj4NCiAgICAgIDxzdG9wIG9mZnNldD0iMCIgc3RvcC1jb2xvcj0iI2ZmZmZmZiIgc3RvcC1vcGFjaXR5PSIuMjIiLz4NCiAgICAgIDxzdG9wIG9mZnNldD0iMSIgc3RvcC1jb2xvcj0iI2ZmZmZmZiIgc3RvcC1vcGFjaXR5PSIwIi8+DQogICAgPC9saW5lYXJHcmFkaWVudD4NCiAgPC9kZWZzPg0KICA8cmVjdCB4PSIyIiB5PSIyIiB3aWR0aD0iNjAiIGhlaWdodD0iNjAiIHJ4PSIxNSIgZmlsbD0idXJsKCN6anAtYmcpIi8+DQogIDxyZWN0IHg9IjIiIHk9IjIiIHdpZHRoPSI2MCIgaGVpZ2h0PSI2MCIgcng9IjE1IiBmaWxsPSJ1cmwoI3pqcC1nbG9zcykiLz4NCiAgPHJlY3QgeD0iMiIgeT0iMiIgd2lkdGg9IjYwIiBoZWlnaHQ9IjYwIiByeD0iMTUiIGZpbGw9Im5vbmUiIHN0cm9rZT0icmdiYSgyNTUsMjU1LDI1NSwuMjgpIiBzdHJva2Utd2lkdGg9IjEuNCIvPg0KICA8cGF0aCBkPSJNMTkgMjEgSDQ1IEwxOSA0MyBINDUiIGZpbGw9Im5vbmUiIHN0cm9rZT0idXJsKCN6anAtbWFyaykiIHN0cm9rZS13aWR0aD0iNy41IiBzdHJva2UtbGluZWNhcD0icm91bmQiIHN0cm9rZS1saW5lam9pbj0icm91bmQiLz4NCjwvc3ZnPg0K'
local PAGE_CSS = [==[
:root{color-scheme:light;--bg:#f5f7fb;--panel:#fff;--ink:#0f172a;--muted:#5b6577;--line:#e3e8f0;--brand:#2563eb;--brand-dark:#1e40af;--danger:#b42318;--shadow:0 18px 50px rgba(15,23,42,.08)}
*{box-sizing:border-box}
html,body{min-height:100%}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:28px 18px;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif;color:var(--ink);background:radial-gradient(1100px 500px at 50% -140px,#e8f0ff 0,rgba(232,240,255,0) 65%),var(--bg);-webkit-font-smoothing:antialiased}
[hidden]{display:none!important}
.shell{width:100%;max-width:440px;display:flex;flex-direction:column;align-items:center}
.brand{display:inline-flex;align-items:center;gap:10px;margin-bottom:20px;color:var(--ink)}
.brand svg{width:34px;height:34px;display:block;filter:drop-shadow(0 4px 10px rgba(37,99,235,.18))}
.brand-name{font-size:20px;font-weight:700;letter-spacing:-.2px}
.panel{width:100%;background:var(--panel);border:1px solid var(--line);border-radius:16px;box-shadow:var(--shadow);padding:32px 28px 26px;text-align:center}
h1{margin:0 0 10px;font-size:22px;line-height:1.35;font-weight:650;letter-spacing:-.2px}
.lead{margin:0 auto 22px;max-width:350px;color:var(--muted);font-size:14px;line-height:1.65;overflow-wrap:anywhere}
.visual{display:flex;flex-direction:column;align-items:center;gap:14px;padding:6px 0 4px}
.spinner{width:44px;height:44px;border-radius:50%;border:3px solid #dbe6fb;border-top-color:var(--brand);animation:spin .9s linear infinite}
@keyframes spin{to{transform:rotate(360deg)}}
.status{font-size:13px;color:var(--muted)}
.progress{width:100%;max-width:260px;height:4px;border-radius:999px;background:#e8edf6;overflow:hidden;position:relative}
.progress::after{content:"";position:absolute;inset:0;width:45%;border-radius:inherit;background:linear-gradient(90deg,var(--brand),#0ea5e9);animation:slide 1.25s ease-in-out infinite}
@keyframes slide{0%{transform:translateX(-110%)}100%{transform:translateX(240%)}}
.captcha-frame{display:flex;align-items:center;justify-content:center;width:100%;max-width:282px;padding:10px;border:1px solid var(--line);border-radius:12px;background:#f8fafc;margin:0 auto 14px}
.captcha-frame img{display:block;width:100%;height:auto;max-width:248px;border-radius:6px;user-select:none;-webkit-user-select:none}
form{display:grid;grid-template-columns:1fr auto;gap:10px;width:100%}
input[type=text]{width:100%;height:44px;border:1px solid #cbd5e1;border-radius:10px;padding:0 14px;font-size:18px;letter-spacing:4px;text-align:center;color:var(--ink);background:#fff;outline:none;transition:border-color .15s,box-shadow .15s}
input[type=text]:focus{border-color:var(--brand);box-shadow:0 0 0 3px rgba(37,99,235,.14)}
button{height:44px;padding:0 18px;border:0;border-radius:10px;background:var(--brand);color:#fff;font-size:14px;font-weight:600;cursor:pointer;transition:background .15s,opacity .15s;white-space:nowrap}
button:hover{background:var(--brand-dark)}
button:focus-visible{outline:2px solid rgba(37,99,235,.55);outline-offset:2px}
button:disabled{opacity:.55;cursor:not-allowed}
.link{display:inline-flex;align-items:center;justify-content:center;height:auto;margin:12px auto 0;padding:4px 6px;background:transparent;color:var(--brand);font-size:13px;font-weight:500}
.link:hover{background:transparent;color:var(--brand-dark);text-decoration:underline}
.error{min-height:20px;margin:12px 0 0;font-size:13px;line-height:1.5;color:var(--danger)}
.notice{margin:0 0 14px;padding:12px 14px;border-radius:10px;background:#fff7e6;border:1px solid #f5d69a;color:#7a4b00;font-size:13px;line-height:1.6;text-align:left}
.noscript{margin:14px 0 0;padding:10px 12px;border-radius:10px;background:#fff7e6;border:1px solid #f5d69a;color:#7a4b00;font-size:13px;line-height:1.6}
.actions{display:flex;justify-content:center;margin-top:8px}
.foot{margin-top:16px;font-size:12px;line-height:1.7;color:#7b8698;text-align:center;overflow-wrap:anywhere}
.foot code{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:11.5px;color:#475569;background:#eef2f7;padding:2px 6px;border-radius:5px}
.dot{margin:0 4px;color:#b6c0cf}
.sr-only{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}
@media(max-width:400px){.panel{padding:26px 18px 22px}form{grid-template-columns:1fr}button{width:100%}}
@media(prefers-reduced-motion:reduce){.spinner,.progress::after{animation-duration:2.5s}}
]==]

local function js_quote(value)
    return "'" .. value:gsub('\\', '\\\\'):gsub("'", "\\'") .. "'"
end

local function page_lang(header)
    local value = header['accept-language']
    if value == nil then
        for key, item in pairs(header) do
            if type(key) == 'string' and key:lower() == 'accept-language' then value = item break end
        end
    end
    if type(value) == 'table' then value = value[1] end
    local first = tostring(value or ''):match('^%s*([%a]+)')
    return not first or first:lower() == 'zh'
end

local function page_shell(zh, title, body, id, text)
    return '<!doctype html><html lang="' .. (zh and 'zh-CN' or 'en') .. '"><head><meta charset="utf-8">' ..
        '<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">' ..
        '<meta name="robots" content="noindex,nofollow">' ..
        '<title>' .. title .. '</title>' ..
        '<link rel="icon" href="' .. PAGE_ICON .. '">' ..
        '<style>' .. PAGE_CSS .. '</style></head><body><main class="shell">' ..
        '<div class="brand">' .. PAGE_LOGO .. '<span class="brand-name">ZJPanel</span></div>' ..
        '<section class="panel">' .. body .. '</section>' ..
        '<footer class="foot"><span>' .. text.ray .. ' <code>' .. id .. '</code></span>' ..
        '<span class="dot">·</span><span>' .. text.protected .. '</span></footer>' ..
        '</main></body></html>'
end

local function render_verification(kind, id, payload, header, zh)
    local site = tostring(ngx.var.server_name or ''):gsub('[^%w%._-]', '')
    if site == '' or site == '_' then site = nil end
    local text
    if zh then
        text = {
            ray = '请求 ID',
            protected = '性能与安全由 ZJPanel 提供',
            challengeTitle = '正在验证您的浏览器 · ZJPanel',
            challengeHead = '正在验证您的浏览器',
            challengeLead = site and (site .. ' 需要先确认您的连接安全。此过程是自动的。') or '请稍候，我们正在检查您的连接。此过程是自动的。',
            status = '正在检查浏览器环境，请稍候…',
            retry = '重试',
            reload = '重新加载',
            noscript = '请启用 JavaScript 和 Cookie 后刷新此页面。',
            unavailable = '验证服务暂时不可用，请稍后重试。',
            fail = '验证未完成，请重试。',
            network = '网络异常，请检查连接后重试。',
            cookies = '浏览器未能保存验证状态。请确认已允许 Cookie，然后重试。',
            captchaTitle = '请验证您是真人 · ZJPanel',
            captchaHead = '请验证您是真人',
            captchaLead = site and (site .. ' 需要先确认您的连接安全。请输入下方图片中的 6 位数字。') or '请输入下方图片中的 6 位数字，验证通过后将自动继续访问。',
            captchaAlt = '图片验证码',
            captchaLabel = '验证码',
            placeholder = '6 位数字',
            verify = '验证',
            checking = '验证中…',
            refresh = '换一张验证码',
            invalid = '请输入图片中的 6 位数字。',
            wrong = '验证码不正确或已失效，请换一张后重试。',
            captchaUnavailable = '验证码暂时无法生成，请稍后重新加载。',
        }
    else
        text = {
            ray = 'Request ID',
            protected = 'Performance & security by ZJPanel',
            challengeTitle = 'Verifying your browser · ZJPanel',
            challengeHead = 'Verifying your browser',
            challengeLead = site and (site .. ' needs to verify your connection before proceeding. This process is automatic.') or 'Please wait while we check your connection. This process is automatic.',
            status = 'Checking your browser, please wait…',
            retry = 'Try again',
            reload = 'Reload',
            noscript = 'Please enable JavaScript and cookies, then refresh this page.',
            unavailable = 'Verification is temporarily unavailable. Please try again shortly.',
            fail = 'Verification did not complete. Please try again.',
            network = 'Network error. Check your connection and try again.',
            cookies = 'Your browser could not save the verification state. Allow cookies, then try again.',
            captchaTitle = 'Verify you are human · ZJPanel',
            captchaHead = 'Verify you are human',
            captchaLead = site and (site .. ' needs to verify your connection. Enter the 6 digits shown below.') or 'Enter the 6 digits shown below. You will continue automatically once verified.',
            captchaAlt = 'Verification image',
            captchaLabel = 'Verification code',
            placeholder = '6 digits',
            verify = 'Verify',
            checking = 'Checking…',
            refresh = 'Get a new code',
            invalid = 'Enter the 6 digits shown in the image.',
            wrong = 'The code is incorrect or expired. Get a new code and try again.',
            captchaUnavailable = 'A verification code cannot be generated right now. Please reload shortly.',
        }
    end

    if kind == 'challenge' then
        if not payload:match('^%x+$') then
            local body = '<h1>' .. text.challengeHead .. '</h1><p class="lead">' .. text.challengeLead .. '</p>' ..
                '<div class="notice">' .. text.unavailable .. '</div>' ..
                '<div class="actions"><button id="retry" type="button">' .. text.reload .. '</button></div>' ..
                '<script>document.getElementById("retry").onclick=function(){location.reload()}</script>'
            return page_shell(zh, text.challengeTitle, body, id, text)
        end
        local js = 'var ZJP_TEXT=' .. '{fail:' .. js_quote(text.fail) .. ',network:' .. js_quote(text.network) ..
            ',cookies:' .. js_quote(text.cookies) .. '};' .. [==[
(function () {
  var token = ']==] .. payload .. [==[';
  var pending = document.getElementById('pending');
  var error = document.getElementById('error');
  var retry = document.getElementById('retry');
  var finished = false;
  function fnv(value) {
    var hash = 2166136261;
    for (var i = 0; i < value.length; i++) {
      hash ^= value.charCodeAt(i);
      hash = Math.imul(hash, 16777619) >>> 0;
    }
    return hash >>> 0;
  }
  function fail(message) {
    if (finished) return;
    finished = true;
    pending.hidden = true;
    error.textContent = message;
    error.hidden = false;
    retry.hidden = false;
  }
  function repeated() {
    try {
      var raw = sessionStorage.getItem('zjp_challenge');
      var now = Date.now();
      var state = raw ? JSON.parse(raw) : null;
      if (!state || !state.t || now - state.t > 15000) state = { t: now, n: 0 };
      state.n += 1;
      state.t = now;
      sessionStorage.setItem('zjp_challenge', JSON.stringify(state));
      return state.n > 3;
    } catch (ignore) {
      return false;
    }
  }
  retry.addEventListener('click', function () {
    try { sessionStorage.removeItem('zjp_challenge'); } catch (ignore) {}
    location.reload();
  });
  function submit(nonce) {
    fetch(location.href, {
      method: 'GET',
      headers: { 'X-Zjp-Challenge': token + ':' + nonce },
      cache: 'no-store',
      credentials: 'same-origin',
      redirect: 'error'
    }).then(function (response) {
      if (!response.ok) { fail(ZJP_TEXT.fail); return; }
      if (repeated()) { fail(ZJP_TEXT.cookies); return; }
      location.reload();
    }).catch(function () { fail(ZJP_TEXT.network); });
  }
  var nonce = 0;
  function work() {
    if (finished) return;
    var end = nonce + 4096;
    while (nonce < end) {
      if ((fnv(token + ':' + nonce) & 65535) === 0) { submit(nonce); return; }
      nonce++;
    }
    if (nonce > 16777216) { fail(ZJP_TEXT.fail); return; }
    setTimeout(work, 0);
  }
  work();
})();
]==]
        local body = '<h1>' .. text.challengeHead .. '</h1><p class="lead">' .. text.challengeLead .. '</p>' ..
            '<div class="visual" id="pending"><div class="spinner" aria-hidden="true"></div>' ..
            '<div class="status" role="status">' .. text.status .. '</div><div class="progress" aria-hidden="true"></div></div>' ..
            '<p id="error" class="error" role="alert" aria-live="polite" hidden></p>' ..
            '<div class="actions"><button id="retry" type="button" hidden>' .. text.retry .. '</button></div>' ..
            '<noscript><div class="noscript">' .. text.noscript .. '</div></noscript>' ..
            '<script>' .. js .. '</script>'
        return page_shell(zh, text.challengeTitle, body, id, text)
    end

    local token, image = payload:match('^(%w+):([%w+/=]+)$')
    if not token or #image < 100 then
        local body = '<h1>' .. text.captchaHead .. '</h1><p class="lead">' .. text.captchaLead .. '</p>' ..
            '<div class="notice">' .. text.captchaUnavailable .. '</div>' ..
            '<div class="actions"><button id="retry" type="button">' .. text.reload .. '</button></div>' ..
            '<script>document.getElementById("retry").onclick=function(){location.reload()}</script>'
        return page_shell(zh, text.captchaTitle, body, id, text)
    end
    local js = 'var ZJP_TEXT=' .. '{invalid:' .. js_quote(text.invalid) .. ',checking:' .. js_quote(text.checking) ..
        ',wrong:' .. js_quote(text.wrong) .. ',network:' .. js_quote(text.network) ..
        ',verify:' .. js_quote(text.verify) .. '};' .. [==[
(function () {
  var token = ']==] .. token .. [==[';
  var form = document.getElementById('captcha-form');
  var input = document.getElementById('code');
  var submit = document.getElementById('submit');
  var refresh = document.getElementById('refresh');
  var error = document.getElementById('error');
  var busy = false;
  function show(message) {
    error.textContent = message;
    error.hidden = false;
  }
  input.addEventListener('input', function () {
    this.value = this.value.replace(/\D/g, '').slice(0, 6);
  });
  refresh.addEventListener('click', function () { location.reload(); });
  form.addEventListener('submit', function (event) {
    event.preventDefault();
    if (busy) return;
    var value = input.value.replace(/\D/g, '');
    if (value.length !== 6) {
      show(ZJP_TEXT.invalid);
      input.focus();
      return;
    }
    busy = true;
    submit.disabled = true;
    input.disabled = true;
    error.hidden = true;
    submit.textContent = ZJP_TEXT.checking;
    fetch(location.href, {
      method: 'GET',
      headers: { 'X-Zjp-Captcha': token + ':' + value },
      cache: 'no-store',
      credentials: 'same-origin',
      redirect: 'error'
    }).then(function (response) {
      if (response.ok) {
        location.reload();
        return;
      }
      busy = false;
      submit.hidden = true;
      show(ZJP_TEXT.wrong);
      refresh.focus();
    }).catch(function () {
      busy = false;
      submit.disabled = false;
      input.disabled = false;
      submit.textContent = ZJP_TEXT.verify;
      show(ZJP_TEXT.network);
      input.focus();
    });
  });
})();
]==]
    local body = '<h1>' .. text.captchaHead .. '</h1><p class="lead">' .. text.captchaLead .. '</p>' ..
        '<div class="captcha-frame"><img src="data:image/png;base64,' .. image .. '" alt="' .. text.captchaAlt ..
        '" width="186" height="48" draggable="false"></div>' ..
        '<form id="captcha-form" novalidate><label class="sr-only" for="code">' .. text.captchaLabel .. '</label>' ..
        '<input id="code" type="text" inputmode="numeric" pattern="[0-9]{6}" maxlength="6" autocomplete="off" spellcheck="false" placeholder="' .. text.placeholder .. '" aria-describedby="error" autofocus>' ..
        '<button id="submit" type="submit">' .. text.verify .. '</button></form>' ..
        '<button id="refresh" class="link" type="button">' .. text.refresh .. '</button>' ..
        '<p id="error" class="error" role="alert" aria-live="polite" hidden></p>' ..
        '<noscript><div class="noscript">' .. text.noscript .. '</div></noscript>' ..
        '<script>' .. js .. '</script>'
    return page_shell(zh, text.captchaTitle, body, id, text)
end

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
if reply == 'invalid' then
    ngx.header['Cache-Control'] = 'no-store'
    return ngx.exit(403)
end
local browser = reply:match('^verified%-browser (%x+)$')
if browser then
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Set-Cookie'] = 'zjp_verified=' .. browser .. '; Path=/; HttpOnly; SameSite=Strict; Max-Age=300' .. (ngx.var.scheme == 'https' and '; Secure' or '')
    return ngx.exit(204)
end
local kind, receipt, payload = reply:match('^verify (%a+) (%w+) (%S+)$')
if kind then
    if mode == 'observe' then return end
    if kind ~= 'challenge' and kind ~= 'captcha' then return unavailable() end
    ngx.ctx.zjp_receipt = receipt
    ngx.header['Cache-Control'] = 'no-store'
    ngx.header['Content-Type'] = 'text/html; charset=utf-8'
    ngx.header['Referrer-Policy'] = 'no-referrer'
    ngx.header['X-Content-Type-Options'] = 'nosniff'
    ngx.header['Content-Security-Policy'] = "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
    ngx.header['X-Zjp-Mitigated'] = kind
    ngx.status = 403
    ngx.say(render_verification(kind, receipt, payload, headers, page_lang(headers)))
    return ngx.exit(ngx.HTTP_OK)
end
local status, id = reply:match('^(%d+) (%w*)$')
status = tonumber(status)
if status == 0 or mode == 'observe' then return end
if status ~= 403 and status ~= 413 and status ~= 429 and status ~= 503 then return unavailable() end
if status == 429 then ngx.header['Retry-After'] = '1' end
ngx.ctx.zjp_receipt = id
return ngx.exit(status)
