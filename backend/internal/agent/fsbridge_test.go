package agent

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFsBridgeStreamClaimOnceAndExpiry(t *testing.T) {
	s := &Service{}
	sess := s.fsBridgeNewSession(7, "pull", 4)
	if s.fsBridgeLookup("nonexistent") != nil {
		t.Fatal("未知 ticket 不应查到会话")
	}
	first := s.fsBridgeClaimStream(sess.ticket)
	if first != sess {
		t.Fatal("首次认领应成功")
	}
	if again := s.fsBridgeClaimStream(sess.ticket); again != nil {
		t.Fatal("同一 ticket 不应允许二次认领 stream 连接")
	}
	// 过期会话不可再用
	sess2 := s.fsBridgeNewSession(7, "pull", 4)
	sess2.expires = time.Now().Add(-time.Second)
	if s.fsBridgeLookup(sess2.ticket) != nil || s.fsBridgeClaimStream(sess2.ticket) != nil {
		t.Fatal("过期 ticket 不应被查到或认领")
	}
}

// TestFsBridgeDownloadHandlerFlow 模拟：浏览器下载 handler 等流到达 → Agent POST 数据流 → 浏览器读完关闭 → Agent POST 收到 200。
func TestFsBridgeDownloadHandlerFlow(t *testing.T) {
	s := &Service{}
	payload := strings.Repeat("hello-fs-bridge", 4096)
	sess := s.fsBridgeNewSession(9, "push", int64(len(payload)))

	pushDone := make(chan int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/agent/fs-bridge/stream" {
			s.FsBridgeStream(w, r)
			return
		}
		s.FsBridgeResult(w, r)
	}))
	defer srv.Close()

	// 1) Agent 数据面发起 POST 推流
	go func() {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/agent/fs-bridge/stream", strings.NewReader(payload))
		req.Header.Set(FsStreamTicketHeader, sess.ticket)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			pushDone <- -1
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		pushDone <- resp.StatusCode
	}()

	// 2) 面板下载侧收到 inbound（模拟 OpenFsDownload 收到入流后返回 FsDownload 给浏览器路由）
	select {
	case in := <-sess.inbound:
		d := &FsDownload{Size: sess.size, Body: in.body, session: sess, owner: s}
		got, err := io.ReadAll(d)
		if err != nil || string(got) != payload {
			t.Fatalf("浏览器侧读取流不一致: len=%d err=%v", len(got), err)
		}
		_ = d.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("超时未收到 Agent 推流")
	}

	if code := <-pushDone; code != http.StatusOK {
		t.Fatalf("完整读完关闭后 Agent POST 应收到 200，实际 %d", code)
	}
}

func TestFsBridgeResultWakesUpload(t *testing.T) {
	s := &Service{}
	sess := s.fsBridgeNewSession(3, "pull", 5)
	sess.src = bytes.NewReader([]byte("abcde"))
	sess.srcSize = 5
	defer s.fsBridgeRemove(sess.ticket)

	go func() {
		time.Sleep(50 * time.Millisecond)
		req, _ := http.NewRequest(http.MethodPost, "/result", strings.NewReader(`{"ok":true,"size":5}`))
		req.Header.Set(FsStreamTicketHeader, sess.ticket)
		rec := httptest.NewRecorder()
		s.FsBridgeResult(rec, req)
	}()

	select {
	case r := <-sess.result:
		if !r.OK || r.Size != 5 {
			t.Fatalf("结果不符: %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 Agent 上传结果回报")
	}
}
