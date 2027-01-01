-- 在任意分块边界上收集有界前缀，原始 ngx.arg 始终不变。
local s = ngx.ctx.zjp_scan
if not s or not s.meta.mime or s.limit == 0 or ngx.is_subrequest then return end
local part = ngx.arg[1]
if not part or #part == 0 then return end
local n = math.min(#part, s.limit - s.size)
if n < #part then s.meta.partial = '1' end
if n > 0 then
    s.parts[#s.parts+1] = part:sub(1, n)
    s.size = s.size + n
end
