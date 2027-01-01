-- log 阶段才能知道真实状态码。回执与响应取样都不阻塞客户端。
local id, scan = ngx.ctx.zjp_receipt, ngx.ctx.zjp_scan
if not id and not scan then return end
local function deliver(premature, socket, msg)
    if premature then return end
    local conn = ngx.socket.tcp()
    conn:settimeout(500)
    if not conn:connect('unix:' .. socket) or not conn:send(msg) then
        ngx.log(ngx.WARN, 'WAF asynchronous delivery failed')
    end
    conn:close()
end
local message
if id then
    message = 'ack ' .. id .. ' ' .. ngx.var.status .. '\n'
else
    scan.meta.status = ngx.var.status
    scan.meta.size = scan.size
    message = {'response ', ngx.var.zjp_waf_revision, ' ', ngx.encode_args(scan.meta), '\n', table.concat(scan.parts)}
end
if not ngx.timer.at(0, deliver, ngx.var.zjp_waf_socket, message) then
    ngx.log(ngx.WARN, 'WAF asynchronous queue full')
end
