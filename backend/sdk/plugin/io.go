package plugin

import "errors"

// IO 是可选的受控 I/O 扩展，不扩大旧版 Context 实现必须满足的方法集。
// 私有文件使用相对路径；Fetch 仅向公网 HTTPS 发请求。外部插件无法直接导入 os 或使用 http.Client。
type IO interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte) error
	Fetch(method, url string, headers map[string]string, body []byte) (int, []byte, error)
}

var errNoIO = errors.New("plugin IO unavailable")

func ReadFile(c Context, name string) ([]byte, error) {
	if fs, ok := c.(IO); ok {
		return fs.ReadFile(name)
	}
	return nil, errNoIO
}
func WriteFile(c Context, name string, data []byte) error {
	if fs, ok := c.(IO); ok {
		return fs.WriteFile(name, data)
	}
	return errNoIO
}
func Fetch(c Context, method, url string, headers map[string]string, body []byte) (int, []byte, error) {
	if client, ok := c.(IO); ok {
		return client.Fetch(method, url, headers, body)
	}
	return 0, nil, errNoIO
}
