package edgewaf

import (
	"fmt"
	"sort"
	"strings"
)

// 并发必须按真实请求生命周期计数。Nginx 自行归还中断、长连接和正常完成的槽位，
// 不将判定进程的并发数冒充业务并发，也不依赖可能丢失的异步日志回执。
type zones struct{ ip, total map[int]bool }

func (z *zones) policy(p Profile, scope int) string {
	mode := p.Mode
	if mode == "block" && p.timeoutMode() != "block" {
		mode = "open"
	}
	value := fmt.Sprintf("%s:%d", mode, p.BodyKB*1024)
	if p.Mode != "block" || p.MaxConcurrent+p.MaxPerIP == 0 {
		return value
	}
	if z.ip == nil {
		z.ip = map[int]bool{}
		z.total = map[int]bool{}
	}
	if p.MaxPerIP > 0 {
		z.ip[p.MaxPerIP] = true
	}
	if p.MaxConcurrent > 0 {
		z.total[p.MaxConcurrent] = true
	}
	return fmt.Sprintf("%s:%d:%d:%d", value, p.MaxPerIP, p.MaxConcurrent, scope)
}
func (z zones) render(b *strings.Builder) string {
	if z.ip == nil {
		return ""
	}
	var inc strings.Builder
	inc.WriteString("limit_conn_status 429;\n")
	// 空键不计数。同一限额共享内存区，站点与具体路由分别计数。
	for _, kind := range []string{"ip", "total"} {
		limits, pattern, key := z.total, "[0-9]+:%d", "$server_name|$1"
		if kind == "ip" {
			limits, pattern, key = z.ip, "%d:[0-9]+", "$server_name|$1|$binary_remote_addr"
		}
		var list []int
		for n := range limits {
			list = append(list, n)
		}
		sort.Ints(list)
		for _, n := range list {
			name := fmt.Sprintf("zjp_con_%s_%d", kind, n)
			fmt.Fprintf(b, "map $zjp_waf_policy $%s {\n    default '';\n    ~^[a-z]+:[0-9]+:%s:([0-9]+)$ '%s';\n}\n", name, fmt.Sprintf(pattern, n), key)
			fmt.Fprintf(b, "limit_conn_zone $%s zone=%s:256k;\n", name, name)
			fmt.Fprintf(&inc, "limit_conn %s %d;\n", name, n)
		}
	}
	return inc.String()
}
