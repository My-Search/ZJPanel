-- 只传递安全属性是否存在。Cookie 值、版本号和原始响应头不离开 Nginx。
local s = ngx.ctx.zjp_scan
if not s or ngx.is_subrequest then return end
-- 重复字段在 ngx.header 中是数组。普通字段按列表读取，Set-Cookie 必须逐条处理。
local function header(name)
    local value = ngx.header[name]
    if type(value) == 'table' then return table.concat(value, ',') end
    return value or ''
end
local mime = header('Content-Type'):lower():match('^%s*([^;,%s]+)') or ''
local flags = {}
local function flag(k) flags[k] = true end
if s.headers then
    if ngx.header['X-Powered-By'] or ngx.header['X-AspNet-Version'] then flag('powered_by') end
    if header('Server'):find('/%d') then flag('server_version') end
    local csp = header('Content-Security-Policy')
    if mime == 'text/html' then
        if not ngx.header['Content-Security-Policy'] then
            flag('csp')
        elseif csp:lower():find("'unsafe-inline'", 1, true) then
            flag('csp_unsafe_inline')
        end
        if not ngx.header['X-Frame-Options'] and not csp:lower():find('frame%-ancestors') then flag('clickjacking') end
    end
    if ngx.var.scheme == 'https' then
        if not ngx.header['Strict-Transport-Security'] then
            flag('hsts')
        else
            local age = header('Strict-Transport-Security'):lower():match('max%-age%s*=%s*(%d+)')
            if not age or tonumber(age) < 15552000 then flag('hsts_max_age') end
        end
    end
    local acao, acac = header('Access-Control-Allow-Origin'), header('Access-Control-Allow-Credentials')
    if acao == '*' and acac:lower() == 'true' then flag('cors_credentials') end
    local first = (header('X-Content-Type-Options') .. ','):lower():match('^%s*([^,]-)%s*,')
    if first ~= 'nosniff' then flag('nosniff') end
    local cookies = ngx.header['Set-Cookie'] or {}
    if type(cookies) == 'string' then cookies = {cookies} end
    for _,v in ipairs(cookies) do
        local attrs = v:lower() .. ';'
        if not attrs:find(';%s*secure%s*;') then flag('cookie_secure') end
        if not attrs:find(';%s*httponly%s*;') then flag('cookie_http_only') end
        if not attrs:find(';%s*samesite%s*=%s*%a+%s*;') then flag('cookie_same_site') end
    end
end
local list = {}
for name in pairs(flags) do list[#list+1] = name end
s.meta.flags = table.concat(list, ',')
s.meta.mime = mime
s.meta.encoding = header('Content-Encoding')
if not s.types:find(',' .. mime .. ',',1,true) then s.limit = 0 end
