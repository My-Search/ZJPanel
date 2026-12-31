package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zjpanel/backend/internal/fsops"
)

func TestFsManageCmdBasicOps(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	c := &client{cfg: config{FileRoots: []string{root}}}

	// list 空路径返回起点信息
	ok, out := c.fsManageCmd(map[string]any{"op": "list", "path": ""})
	if !ok {
		t.Fatalf("list 失败: %s", out)
	}
	// mkdir + write + read + stat
	sub := filepath.Join(root, "conf")
	ok, out = c.fsManageCmd(map[string]any{"op": "mkdir", "path": sub})
	if !ok {
		t.Fatalf("mkdir 失败: %s", out)
	}
	p := filepath.Join(sub, "app.conf")
	ok, out = c.fsManageCmd(map[string]any{"op": "write", "path": p, "content": "port=8080"})
	if !ok {
		t.Fatalf("write 失败: %s", out)
	}
	ok, out = c.fsManageCmd(map[string]any{"op": "read", "path": p})
	if !ok || !strings.Contains(out, "port=8080") {
		t.Fatalf("read 失败: %v %s", ok, out)
	}
	ok, out = c.fsManageCmd(map[string]any{"op": "stat", "path": p})
	if !ok || !strings.Contains(out, `"size":9`) {
		t.Fatalf("stat 失败: %s", out)
	}
	// 触碰已有文件不应截断内容
	if ok, out := c.fsManageCmd(map[string]any{"op": "touch", "path": p}); !ok {
		t.Fatalf("touch 失败: %s", out)
	}
	if b, _ := os.ReadFile(p); string(b) != "port=8080" {
		t.Fatalf("touch 截断了文件: %q", b)
	}
	// rename + chmod + compress + decompress + delete
	p2 := filepath.Join(sub, "renamed.conf")
	if ok, out = c.fsManageCmd(map[string]any{"op": "rename", "from": p, "to": p2}); !ok {
		t.Fatalf("rename 失败: %s", out)
	}
	if ok, out = c.fsManageCmd(map[string]any{"op": "chmod", "path": p2, "mode": "0644"}); !ok {
		t.Fatalf("chmod 失败: %s", out)
	}
	arc := filepath.Join(root, "arc.zip")
	if ok, out = c.fsManageCmd(map[string]any{"op": "compress", "paths": []any{p2}, "format": "zip", "dest": arc}); !ok {
		t.Fatalf("compress 失败: %s", out)
	}
	extDir := filepath.Join(root, "ext")
	_ = os.Mkdir(extDir, 0o755)
	if ok, out = c.fsManageCmd(map[string]any{"op": "decompress", "path": arc, "destDir": extDir}); !ok {
		t.Fatalf("decompress 失败: %s", out)
	}
	// fileRoots 越界拒绝
	if ok, _ = c.fsManageCmd(map[string]any{"op": "write", "path": filepath.Join(outside, "x"), "content": "x"}); ok {
		t.Fatal("fileRoots 之外写入应被拒绝")
	}
	if ok, out = c.fsManageCmd(map[string]any{"op": "delete", "paths": []any{p2}}); !ok {
		t.Fatalf("delete 失败: %s", out)
	}
	_ = fsops.ListResult{}
}

func TestFsStreamPushPullEndToEnd(t *testing.T) {
	dir := t.TempDir()
	srcContent := strings.Repeat("0123456789abcdef", 8192) // 128KB
	srcFile := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(srcFile, []byte(srcContent), 0o644); err != nil {
		t.Fatal(err)
	}
	dstFile := filepath.Join(dir, "sub", "dst.bin")

	type report struct {
		OK    bool   `json:"ok"`
		Size  int64  `json:"size"`
		Error string `json:"error"`
	}
	mu := sync.Mutex{}
	reports := map[string][]report{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ticket := r.Header.Get(fsStreamTicketHeader)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/agent/fs-bridge/stream":
			// push：面板接收 Agent 上传的文件流
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != srcContent {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/agent/fs-bridge/stream":
			// pull：面板把 srcContent 发给 Agent
			w.Header().Set("Content-Length", fmt.Sprint(len(srcContent)))
			_, _ = w.Write([]byte(srcContent))
		case r.URL.Path == "/api/agent/fs-bridge/result":
			var rep report
			_ = json.NewDecoder(r.Body).Decode(&rep)
			mu.Lock()
			reports[ticket] = append(reports[ticket], rep)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	waitReport := func(ticket string) report {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			rs := reports[ticket]
			mu.Unlock()
			if len(rs) > 0 {
				return rs[0]
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("未等到传输结果回报")
		return report{}
	}

	c := &client{cfg: config{Panel: srv.URL}, rootCtx: context.Background()}

	// push 下载测试
	ok, out := c.fsStreamCmd(map[string]any{
		"id": "push1", "mode": "push", "path": srcFile, "url": "/api/agent/fs-bridge/stream", "ticket": "tk-push", "size": len(srcContent),
	})
	if !ok {
		t.Fatalf("push 指令失败: %s", out)
	}
	if rep := waitReport("tk-push"); !rep.OK {
		t.Fatalf("push 结果失败: %+v", rep)
	}

	// pull 上传测试
	ok, out = c.fsStreamCmd(map[string]any{
		"id": "pull1", "mode": "pull", "path": dstFile, "url": "/api/agent/fs-bridge/stream", "ticket": "tk-pull", "size": len(srcContent),
	})
	if !ok {
		t.Fatalf("pull 指令失败: %s", out)
	}
	if rep := waitReport("tk-pull"); !rep.OK {
		t.Fatalf("pull 结果失败: %+v", rep)
	}
	b, err := os.ReadFile(dstFile)
	if err != nil || string(b) != srcContent {
		t.Fatalf("pull 落盘内容不一致: len=%d err=%v", len(b), err)
	}

	// 预期大小与实发不符时 pull 必须失败且不写正式文件
	badDst := filepath.Join(dir, "bad.bin")
	ok, _ = c.fsStreamCmd(map[string]any{
		"id": "pull2", "mode": "pull", "path": badDst, "url": "/api/agent/fs-bridge/stream", "ticket": "tk-bad", "size": len(srcContent) + 10,
	})
	if !ok {
		t.Fatal("pull 准备应通过")
	}
	if rep := waitReport("tk-bad"); rep.OK {
		t.Fatal("字节数不足时必须判失败")
	}
	if _, err := os.Stat(badDst); !os.IsNotExist(err) {
		t.Fatal("失败的上传不应留下正式目标文件")
	}
}
