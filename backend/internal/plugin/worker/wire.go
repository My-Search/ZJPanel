// Package worker 在独立子进程里执行外部插件。协议只允许有限的值类型，绝不传递面板对象、文件句柄或数据库连接。
package worker

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	sdk "zjpanel/backend/sdk/plugin"
)

const (
	Command  = "plugin-worker"
	maxFrame = 8 << 20
	maxBody  = 2 << 20
)

// 能力检查由父进程按每条请求执行，而不是依赖插件遵守声明。
var permissions = map[string]string{
	"route": "http.route", "public": "http.public", "cron": "cron", "event": "events",
	"mcp": "mcp.register", "alias": "mcp.register", "inherit": "mcp.inherit",
	"dns": "cert.dns", "deploy": "cert.deploy", "notify": "notify.send",
	"exec": "host.exec", "read": "fs.private", "write": "fs.private", "fetch": "network.http",
	"badge": "ui", "get": "", "set": "", "log": "",
}

func KnownPermission(name string) bool {
	if name == "host.select" {
		return true
	}
	for _, v := range permissions {
		if v != "" && v == name {
			return true
		}
	}
	return false
}

// 一个 worker 一次只运行一个入口；期间可同步反调宿主 SDK。空 Op 表示响应。
type message struct {
	Op        string              `json:"op,omitempty"`
	Error     string              `json:"error,omitempty"`
	ID        int                 `json:"id,omitempty"`
	Key       string              `json:"key,omitempty"`
	Text      string              `json:"text,omitempty"`
	Args      []string            `json:"args,omitempty"`
	Data      map[string]any      `json:"data,omitempty"`
	Values    map[string]string   `json:"values,omitempty"`
	Body      []byte              `json:"body,omitempty"`
	Header    http.Header         `json:"header,omitempty"`
	Code      int                 `json:"code,omitempty"`
	Host      uint                `json:"host,omitempty"`
	Options   *sdk.MCPToolOptions `json:"options,omitempty"`
	Inherited *sdk.InheritedMCP   `json:"inherited,omitempty"`
	Fields    []sdk.FieldDef      `json:"fields,omitempty"`
	Deploy    *sdk.DeployArgs     `json:"deploy,omitempty"`
}

type wire struct {
	in  io.Reader
	out io.Writer
}

func (w wire) write(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > maxFrame {
		return fmt.Errorf("RPC > %d", maxFrame)
	}
	if err = binary.Write(w.out, binary.BigEndian, uint32(len(b))); err != nil {
		return err
	}
	_, err = w.out.Write(b)
	return err
}
func (w wire) read() (message, error) {
	var n uint32
	if err := binary.Read(w.in, binary.BigEndian, &n); err != nil {
		return message{}, err
	}
	if n == 0 || n > maxFrame {
		return message{}, fmt.Errorf("RPC length: %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(w.in, b); err != nil {
		return message{}, err
	}
	var m message
	err := json.Unmarshal(b, &m)
	return m, err
}
