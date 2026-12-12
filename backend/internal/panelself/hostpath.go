package panelself

// 容器内路径 → 宿主机路径换算。
//
// 为什么需要它：面板容器把宿主机目录挂进来（官方部署 /opt:/opt、./data:/data），
// 容器内写出的文件在宿主机上是另一个路径。工具把「容器内路径」交给模型后，模型
// 用 read_file 去读会失败——read_file 作用于宿主机文件系统，看不到容器内的 /data。
// 这个差异无法从配置推断（用户可能改了 compose 的挂载），只能按实际挂载表换算。
//
// 换算依据是 /proc/self/mountinfo：bind 挂载的第 4 个字段（文件系统内根）就是
// 宿主机上的源路径，例如
//
//	1437 1427 253:2 /opt/zjpanel/data /data rw,relatime - ext4 /dev/vda2 rw
//	                 ^^^^^^^^^^^^^^^^ 宿主机源      ^^^^ 容器内挂载点
//
// 取「挂载点最长匹配」的那条，把剩余部分拼到源路径后面即可。只认真实块设备上的
// 挂载（source 以 /dev/ 开头）：overlay 根、proc/sysfs 等伪文件系统的 root 字段
// 与宿主机路径无关，参与换算只会给出错误结果。

import (
	"os"
	"path/filepath"
	"strings"
)

// mountInfoPath 挂载表路径（测试可替换）。
var mountInfoPath = "/proc/self/mountinfo"

// mountEntry 一条 bind 挂载：容器内挂载点 → 宿主机源路径。
type mountEntry struct {
	Point string // 容器内挂载点（已反转义）
	Root  string // 宿主机源路径（已反转义）
}

// HostPath 把面板容器内的路径换算成宿主机路径。
//
// 非容器部署、路径为空、或没有任何挂载覆盖该路径时原样返回——换算失败时宁可
// 返回容器内路径（至少在本机文件工具里还能用），也不要编造一个不存在的宿主机路径。
func HostPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return p
	}
	s := Current()
	if s == nil || !s.Containerized {
		return p
	}
	clean := filepath.Clean(p)
	entries, err := readMountTable()
	if err != nil {
		return p
	}
	best := mountEntry{}
	found := false
	for _, m := range entries {
		if !withinMount(clean, m.Point) {
			continue
		}
		if !found || len(m.Point) > len(best.Point) {
			best, found = m, true
		}
	}
	if !found {
		return p
	}
	rest := strings.TrimPrefix(clean, best.Point)
	host := filepath.Join(best.Root, rest)
	if host == "" {
		return p
	}
	return host
}

// withinMount 判断路径是否落在挂载点内（按路径段比较，避免 /data 命中 /database）。
func withinMount(p, point string) bool {
	if point == "/" || point == "" {
		return true
	}
	if p == point {
		return true
	}
	return strings.HasPrefix(p, point+string(filepath.Separator))
}

// readMountTable 解析挂载表，只保留真实块设备上的挂载。
func readMountTable() ([]mountEntry, error) {
	data, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return nil, err
	}
	return parseMountInfo(string(data)), nil
}

// parseMountInfo 从 mountinfo 文本里提取 bind 挂载。
//
// 行格式（空格分隔，可选字段段以 " - " 结束）：
//
//	ID 父ID 主:次 文件系统内根 挂载点 挂载选项 [可选字段...] - 文件系统类型 源 超级块选项
func parseMountInfo(text string) []mountEntry {
	out := make([]mountEntry, 0, 16)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 用 " - " 切分：前半是挂载属性，后半是文件系统类型/源。
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		pre := strings.Fields(line[:sep])
		post := strings.Fields(line[sep+3:])
		if len(pre) < 5 || len(post) < 2 {
			continue
		}
		source := post[1]
		// 只认块设备：overlay/proc/sysfs/tmpfs 等的 root 字段与宿主机路径无关。
		if !strings.HasPrefix(source, "/dev/") {
			continue
		}
		root := unescapeMountField(pre[3])
		point := unescapeMountField(pre[4])
		if root == "" || point == "" {
			continue
		}
		out = append(out, mountEntry{Point: point, Root: root})
	}
	return out
}

// unescapeMountField 还原 mountinfo 的八进制转义（空格 \040、制表 \011、换行 \012、反斜杠 \134）。
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+3 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		code := s[i+1 : i+4]
		if v, ok := octalByte(code); ok {
			b.WriteByte(v)
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// octalByte 解析三位八进制（mountinfo 只用到 040/011/012/134）。
func octalByte(s string) (byte, bool) {
	var v int
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '7' {
			return 0, false
		}
		v = v*8 + int(s[i]-'0')
	}
	if v > 255 {
		return 0, false
	}
	return byte(v), true
}
