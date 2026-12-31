// 文件管理的 Agent 通道：FsManage 同步指令 + 面板↔Agent 大文件流式桥。
//
// 终端与文件管理在 Agent 在线时走本通道，不再依赖主机的 SSH 密码或私钥。
// 数据面安全模型与主机间传输（transfer.go）一致：
//   - 一次性 ticket（X-Fs-Stream-Ticket 头）、10 分钟过期、绑定会话与方向，stream 在锁内一次性认领；
//   - 面板不落盘：push（下载）直接把 Agent POST 流写给浏览器响应；pull（上传）把浏览器文件流写给 Agent GET 响应；
//   - Agent 拉满预期字节数并原子 rename 后才回报 ok，上传成功不会有「半截文件已生效」的假成功。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/fsops"
)

// FsStreamTicketHeader 与 cmd/zjagent/fsmanage.go 保持一致。
const FsStreamTicketHeader = "X-Fs-Stream-Ticket"

const (
	fsBridgeTicketTTL   = 10 * time.Minute
	fsBridgeExecTimeout = 25 * time.Second
	fsBridgeArriveWait  = 45 * time.Second
)

type fsBridgeResult struct {
	OK    bool   `json:"ok"`
	Size  int64  `json:"size"`
	Error string `json:"error"`
}

type fsBridgeInbound struct {
	body io.ReadCloser
}

type fsBridgeSession struct {
	id            string
	hostID        uint
	kind          string // "push" = Agent 推给浏览器（下载）；"pull" = 浏览器推给 Agent（上传）
	ticket        string
	expires       time.Time
	streamClaimed bool
	size          int64
	src           io.Reader
	srcSize       int64
	inbound       chan fsBridgeInbound
	result        chan fsBridgeResult
	done          chan struct{}
	doneOnce      sync.Once

	errMu  sync.Mutex
	errMsg string
}

func (s *fsBridgeSession) finish(errMsg string) {
	s.doneOnce.Do(func() {
		s.errMu.Lock()
		s.errMsg = errMsg
		s.errMu.Unlock()
		close(s.done)
	})
}

func (s *fsBridgeSession) errString() string {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.errMsg
}

// FsDownload 一次从 Agent 下载远端文件的数据句柄（实现 io.ReadCloser）。
type FsDownload struct {
	Size      int64
	Body      io.ReadCloser
	session   *fsBridgeSession
	owner     *Service
	readBytes int64
	closeOnce sync.Once
}

func (d *FsDownload) Read(p []byte) (int, error) {
	n, err := d.Body.Read(p)
	d.readBytes += int64(n)
	return n, err
}

func (d *FsDownload) Close() error {
	var cerr error
	d.closeOnce.Do(func() {
		cerr = d.Body.Close()
		msg := ""
		if cerr != nil {
			msg = cerr.Error()
		} else if d.readBytes != d.session.size {
			msg = fmt.Sprintf("文件流字节数不符（已读 %d/%d 字节）", d.readBytes, d.session.size)
		}
		d.session.finish(msg)
		d.owner.fsBridgeRemove(d.session.ticket)
	})
	return cerr
}

// FsManage 下发 fs_manage 指令并解析 JSON 结果。
func (s *Service) FsManage(hostID uint, op string, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	params["op"] = op
	timeout := 30 * time.Second
	if op == "compress" || op == "decompress" {
		timeout = 5 * time.Minute
	}
	res, err := s.Exec(hostID, "fs_manage", params, timeout)
	if err != nil {
		return nil, err
	}
	if res == nil || !res.OK {
		msg := "文件操作失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return nil, errors.New(msg)
	}
	out := map[string]any{}
	if strings.TrimSpace(res.Output) != "" {
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			return nil, fmt.Errorf("解析文件操作结果失败: %w", err)
		}
	}
	return out, nil
}

// FsManageList 列目录并返回强类型结果（供跨平台前端导航直接使用 Path/Parent/Roots/Sep）。
func (s *Service) FsManageList(hostID uint, dir string) (*fsops.ListResult, error) {
	out, err := s.FsManage(hostID, "list", map[string]any{"path": dir})
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(out)
	var res fsops.ListResult
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, err
	}
	if res.Entries == nil {
		res.Entries = []fsops.Entry{}
	}
	return &res, nil
}

func (s *Service) fsBridgeNewSession(hostID uint, kind string, size int64) *fsBridgeSession {
	sess := &fsBridgeSession{
		id: randomHex(16), hostID: hostID, kind: kind, ticket: randomHex(24),
		expires: time.Now().Add(fsBridgeTicketTTL), size: size,
		inbound: make(chan fsBridgeInbound, 1), result: make(chan fsBridgeResult, 1), done: make(chan struct{}),
	}
	s.fsBridgeMu.Lock()
	if s.fsBridge == nil {
		s.fsBridge = map[string]*fsBridgeSession{}
	}
	now := time.Now()
	for t, old := range s.fsBridge {
		if now.After(old.expires) {
			delete(s.fsBridge, t)
		}
	}
	s.fsBridge[sess.ticket] = sess
	s.fsBridgeMu.Unlock()
	return sess
}

func (s *Service) fsBridgeRemove(ticket string) {
	s.fsBridgeMu.Lock()
	delete(s.fsBridge, ticket)
	s.fsBridgeMu.Unlock()
}

func (s *Service) fsBridgeLookup(ticket string) *fsBridgeSession {
	if strings.TrimSpace(ticket) == "" {
		return nil
	}
	s.fsBridgeMu.Lock()
	defer s.fsBridgeMu.Unlock()
	sess := s.fsBridge[ticket]
	if sess == nil || time.Now().After(sess.expires) {
		return nil
	}
	return sess
}

// fsBridgeClaimStream 在锁内原子认领 stream 数据面连接：一次性、防并发重放。
func (s *Service) fsBridgeClaimStream(ticket string) *fsBridgeSession {
	s.fsBridgeMu.Lock()
	defer s.fsBridgeMu.Unlock()
	sess := s.fsBridge[ticket]
	if sess == nil || sess.streamClaimed || time.Now().After(sess.expires) {
		return nil
	}
	sess.streamClaimed = true
	return sess
}

// OpenFsDownload 建立从 Agent 到浏览器下载流的桥：先 stat 拿精确大小，再异步下发 push，
// 等 Agent 的 POST 数据流到达面板后才返回给路由层写响应头（打不开文件时浏览器拿到明确错误而非空文件）。
func (s *Service) OpenFsDownload(ctx context.Context, hostID uint, p string) (*FsDownload, error) {
	out, err := s.FsManage(hostID, "stat", map[string]any{"path": p})
	if err != nil {
		return nil, err
	}
	var st struct {
		IsDir bool  `json:"isDir"`
		Size  int64 `json:"size"`
	}
	raw, ok := out["stat"]
	if !ok {
		return nil, errors.New("未获取到文件信息")
	}
	b, _ := json.Marshal(raw)
	_ = json.Unmarshal(b, &st)
	if st.IsDir {
		return nil, errors.New("目标是目录，无法直接下载")
	}

	sess := s.fsBridgeNewSession(hostID, "push", st.Size)
	res, err := s.Exec(hostID, "fs_stream", map[string]any{
		"id": sess.id, "mode": "push", "path": p,
		"url": "/api/agent/fs-bridge/stream", "ticket": sess.ticket, "size": st.Size,
	}, fsBridgeExecTimeout)
	if err != nil || res == nil || !res.OK {
		sess.finish("Agent 下发下载指令失败")
		s.fsBridgeRemove(sess.ticket)
		if err != nil {
			return nil, err
		}
		if res != nil && res.Output != "" {
			return nil, errors.New(res.Output)
		}
		return nil, errors.New("Agent 下载指令执行失败")
	}

	arriveTimer := time.NewTimer(fsBridgeArriveWait)
	defer arriveTimer.Stop()
	select {
	case in := <-sess.inbound:
		return &FsDownload{Size: st.Size, Body: in.body, session: sess, owner: s}, nil
	case r := <-sess.result:
		sess.finish(r.Error)
		s.fsBridgeRemove(sess.ticket)
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		return nil, errors.New("Agent 文件读取失败")
	case <-arriveTimer.C:
		sess.finish("等待 Agent 文件流超时")
		s.fsBridgeRemove(sess.ticket)
		return nil, errors.New("等待 Agent 文件流超时")
	case <-ctx.Done():
		sess.finish("客户端取消下载")
		s.fsBridgeRemove(sess.ticket)
		return nil, ctx.Err()
	}
}

// BridgeUpload 把浏览器上传的 src 流通过面板数据面交给 Agent 写入目标路径并等待原子落盘结果。
func (s *Service) BridgeUpload(ctx context.Context, hostID uint, p string, src io.Reader, size int64) (int64, error) {
	sess := s.fsBridgeNewSession(hostID, "pull", size)
	sess.src = src
	sess.srcSize = size
	defer s.fsBridgeRemove(sess.ticket)

	res, err := s.Exec(hostID, "fs_stream", map[string]any{
		"id": sess.id, "mode": "pull", "path": p,
		"url": "/api/agent/fs-bridge/stream", "ticket": sess.ticket, "size": size,
	}, fsBridgeExecTimeout)
	if err != nil {
		return 0, err
	}
	if res == nil || !res.OK {
		msg := "Agent 上传准备失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return 0, errors.New(msg)
	}

	select {
	case r := <-sess.result:
		if !r.OK {
			msg := r.Error
			if msg == "" {
				msg = "Agent 写入文件失败"
			}
			return 0, errors.New(msg)
		}
		return r.Size, nil
	case <-ctx.Done():
		if c, ok := src.(io.Closer); ok {
			_ = c.Close() // 关闭本地读取句柄使仍在进行的流拷贝立即退出
		}
		return 0, ctx.Err()
	case <-time.After(30 * time.Minute):
		return 0, errors.New("上传文件超时")
	}
}

// FlushWriter 每写一块立即下发，避免大文件下载时积在 bufio 中延迟首字节。
type flushWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw *flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}

// FsBridgeStream Agent 数据面入口：POST = push（Agent 上传流给面板），GET = pull（Agent 从面板拉流）。
func (s *Service) FsBridgeStream(w http.ResponseWriter, r *http.Request) {
	sess := s.fsBridgeClaimStream(r.Header.Get(FsStreamTicketHeader))
	if sess == nil {
		http.Error(w, "ticket 无效或已消费", http.StatusUnauthorized)
		return
	}

	if r.Method == http.MethodPost {
		if sess.kind != "push" {
			http.Error(w, "方向不匹配", http.StatusBadRequest)
			return
		}
		select {
		case sess.inbound <- fsBridgeInbound{body: r.Body}:
		case <-time.After(10 * time.Second):
			sess.finish("下载会话已结束")
			s.fsBridgeRemove(sess.ticket)
			http.Error(w, "下载会话已结束", http.StatusRequestTimeout)
			return
		}
		<-sess.done
		msg := sess.errString()
		s.fsBridgeRemove(sess.ticket)
		if msg != "" {
			http.Error(w, msg, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method == http.MethodGet {
		if sess.kind != "pull" {
			http.Error(w, "方向不匹配", http.StatusBadRequest)
			return
		}
		defer s.fsBridgeRemove(sess.ticket)
		w.Header().Set("Content-Type", "application/octet-stream")
		if sess.srcSize >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(sess.srcSize, 10))
		}
		fw := &flushWriter{w: w}
		if f, ok := w.(http.Flusher); ok {
			fw.f = f
		}
		_, _ = io.Copy(fw, sess.src)
		return
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// FsBridgeResult Agent 上报 push/pull 终态。
func (s *Service) FsBridgeResult(w http.ResponseWriter, r *http.Request) {
	sess := s.fsBridgeLookup(r.Header.Get(FsStreamTicketHeader))
	if sess != nil {
		var res fsBridgeResult
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&res)
		select {
		case sess.result <- res:
		default:
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}
