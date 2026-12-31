-- log 阶段才能知道实际返回的状态码。回执失败保留 requested，不推断拦截成功。
local id = ngx.ctx.zjp_receipt
if not id then return end
local function ack(premature, socket, msg)
    if premature then return end
    local conn = ngx.socket.tcp()
    conn:settimeout(500)
    if conn:connect('unix:' .. socket) then
        conn:send(msg)
        conn:close()
    end
end
ngx.timer.at(0, ack, ngx.var.zjp_waf_socket, 'ack ' .. id .. ' ' .. ngx.var.status .. '\n')
