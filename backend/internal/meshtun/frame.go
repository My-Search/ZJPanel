package meshtun

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/coder/websocket"
)

// readyFrame 面板准入通过后的回执（与 relay 包的 ready 同形）。
type readyFrame struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// writeJSON 以文本帧写一帧 JSON。
func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, b)
}

// checkReady 解析面板回执，ok=false 时把原因作为错误返回。
func checkReady(msg []byte) error {
	var r readyFrame
	if err := json.Unmarshal(msg, &r); err != nil {
		return fmt.Errorf("解析隧道准入响应失败: %w", err)
	}
	if !r.OK {
		if r.Error == "" {
			return fmt.Errorf("隧道准入被拒绝")
		}
		return fmt.Errorf("隧道准入被拒绝: %s", r.Error)
	}
	return nil
}

// WriteReady 面板侧回执：供 http 层在 Accept 之前写。
func WriteReady(ctx context.Context, conn *websocket.Conn, err error) error {
	if err != nil {
		return writeJSON(ctx, conn, readyFrame{OK: false, Error: err.Error()})
	}
	return writeJSON(ctx, conn, readyFrame{OK: true})
}
