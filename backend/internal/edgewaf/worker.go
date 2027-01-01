package edgewaf

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type WorkerHealth struct {
	RuntimeStats
	P95         int64  `json:"p95"`
	P99         int64  `json:"p99"`
	Samples     int    `json:"samples"`
	BodyBytes   int64  `json:"bodyBytes"`
	Overloads   uint64 `json:"overloads"`
	Online      bool   `json:"online"`
	Loaded      []uint `json:"loaded"`
	Queue       int    `json:"queue"`
	Errors      uint64 `json:"errors"`
	WriteFailed bool   `json:"writeFailed"`
	LastMicros  int64  `json:"lastMicros"`
}

type worker struct {
	metrics    workerCounters
	reserved   atomic.Int64
	overloads  atomic.Uint64
	durations  [1024]int64
	checks     int
	stream     *stream
	mu         sync.Mutex
	compileMu  sync.Mutex // 冷启动/并发预热只编译一次；不阻塞已命中快照
	cache      map[uint]*snapshot
	published  uint // 冷加载时刷新，防止连续预热失败的候选挤掉线上快照
	lastMicros int64
}
type snapshot struct {
	traffic map[string]Traffic
	e       *Engine
	users   int
	last    time.Time
}

// 编译不占用正在服务的快照锁；发布前预热，重启后也能从独立库按版本加载。
func (w *worker) acquire(id uint) (*Engine, func(), error) {
	w.mu.Lock()
	snap := w.cache[id]
	if snap == nil {
		w.mu.Unlock()
		w.compileMu.Lock()
		defer w.compileMu.Unlock()
		w.mu.Lock()
		snap = w.cache[id]
	}
	if snap == nil {
		w.mu.Unlock()
		var r Revision
		if err := w.stream.store.db.First(&r, id).Error; err != nil {
			return nil, nil, err
		}
		var cfg Config
		if err := json.Unmarshal(r.Data, &cfg); err != nil {
			return nil, nil, err
		}
		var published uint
		if err := w.stream.store.db.Model(&Revision{}).Where("published = ?", true).
			Select("COALESCE(MAX(id), 0)").Scan(&published).Error; err != nil {
			return nil, nil, err
		}
		e, err := Compile(w.stream.store.dir, cfg)
		if err != nil {
			return nil, nil, err
		}
		w.mu.Lock()
		w.published = published
		snap = &snapshot{e: e}
		w.cache[id] = snap
	}
	snap.users++
	snap.last = time.Now()
	w.mu.Unlock()
	return snap.e, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		snap.users--
		for len(w.cache) > 2 {
			var victim uint
			for k, v := range w.cache {
				if k != w.published && v.users == 0 && (victim == 0 || v.last.Before(w.cache[victim].last)) {
					victim = k
				}
			}
			if victim == 0 {
				break
			}
			w.cache[victim].e.Close()
			delete(w.cache, victim)
		}
	}, nil
}

func (w *worker) handle(conn net.Conn) {
	defer conn.Close()
	defer func() {
		if recover() != nil {
			w.stream.failures.Add(1)
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	// 小请求和回执只分配默认读缓冲，按需增长并保留协议行的硬上限。
	r := bufio.NewReader(conn)
	line, err := r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		buf := append([]byte(nil), line...)
		for err == bufio.ErrBufferFull && len(buf) < 256<<10 {
			line, err = r.ReadSlice('\n')
			buf = append(buf, line...)
		}
		line = buf
	}
	if err != nil {
		w.stream.failures.Add(1)
		return
	}
	cmd, arg, _ := strings.Cut(string(line[:len(line)-1]), " ")
	switch cmd {
	case "coverage":
		n, err := strconv.ParseUint(arg, 10, 32)
		if err != nil {
			return
		}
		w.mu.Lock()
		snap := w.cache[uint(n)]
		if snap == nil {
			w.mu.Unlock()
			return
		}
		out := maps.Clone(snap.traffic)
		w.mu.Unlock()
		_ = json.NewEncoder(conn).Encode(out)
		return
	case "health":
		w.mu.Lock()
		h := WorkerHealth{
			Online: true, LastMicros: w.lastMicros,
			Queue:  len(w.stream.queue) + len(w.stream.acks) + int(w.stream.pending.Load()),
			Errors: w.stream.failures.Load(), WriteFailed: w.stream.writeFailed.Load(),
		}
		for id := range w.cache {
			h.Loaded = append(h.Loaded, id)
		}
		sample := slices.Clone(w.durations[:min(w.checks, len(w.durations))])
		w.mu.Unlock()
		h.RuntimeStats = w.stats()
		h.Samples = len(sample)
		h.Overloads = w.overloads.Load()
		h.BodyBytes = w.reserved.Load()
		if len(sample) > 0 {
			slices.Sort(sample)
			h.P95 = sample[(len(sample)*95-1)/100]
			h.P99 = sample[(len(sample)*99-1)/100]
		}
		_ = json.NewEncoder(conn).Encode(h)
		return
	case "ack":
		id, code, ok := strings.Cut(arg, " ")
		n, _ := strconv.Atoi(code)
		if !ok || len(id) > 64 || n < 400 {
			return
		}
		select {
		case w.stream.acks <- receipt{id, n}:
		case <-time.After(time.Second):
			w.metrics.receipts.Add(1)
			w.stream.failures.Add(1)
		}
		return
	case "warm", "check", "response":
	default:
		return
	}
	version, data, _ := strings.Cut(arg, " ")
	n, err := strconv.ParseUint(version, 10, 32)
	if err != nil || n == 0 {
		return
	}
	if cmd == "warm" {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	e, release, err := w.acquire(uint(n))
	if err != nil {
		w.stream.failures.Add(1)
		slog.Warn("WAF 无法加载规则版本", "id", n, "err", err)
		if cmd == "warm" {
			fmt.Fprintln(conn, "invalid")
		}
		return
	}
	defer release()
	if cmd == "warm" {
		fmt.Fprintln(conn, "ok")
		return
	}
	if cmd == "response" {
		if w.response(e, uint(n), data, r) != nil {
			w.metrics.missedResponses.Add(1)
			w.stream.failures.Add(1)
		}
		return
	}
	meta, raw, ok := strings.Cut(data, "\t")
	if !ok {
		return
	}
	v, err := url.ParseQuery(meta)
	if err != nil {
		return
	}
	headers, err := url.ParseQuery(raw)
	if err != nil {
		return
	}
	q := Request{
		Site: strings.ToLower(v.Get("site")), IP: v.Get("ip"), ServerIP: v.Get("server"),
		Scheme: v.Get("scheme"), Protocol: v.Get("protocol"), Method: v.Get("method"),
		URI: v.Get("uri"), Path: v.Get("path"), Headers: http.Header{},
		BodySkipped: v.Get("skipped") == "1", Incomplete: v.Get("partial") == "1",
		IPRewritten: v.Get("rewritten") == "1",
	}
	q.Peer = v.Get("peer")
	q.Port, _ = strconv.Atoi(v.Get("port"))
	q.ServerPort, _ = strconv.Atoi(v.Get("serverPort"))
	if q.Site == "" || q.Method == "" || q.URI == "" || net.ParseIP(q.IP) == nil {
		return
	}
	for k, vals := range headers {
		for _, value := range vals {
			q.Headers.Add(k, value)
		}
	}
	if q.Headers.Get("Host") == "" && v.Get("host") != "" {
		q.Headers.Set("Host", v.Get("host"))
	}
	name, _ := e.config.resolve(q.Site, q.Path, q.Method)
	p := e.config.Profiles[name]
	if p.Mode == "off" {
		fmt.Fprintln(conn, "0")
		return
	}
	if !q.Incomplete && v.Has("size") {
		size, err := strconv.Atoi(v.Get("size"))
		if err != nil || size < 0 || size > p.BodyKB*1024 {
			return
		}
		if size > 0 {
			// 统一限制所有版本、连接正在持有的原始和解压检查副本。过载交给 Lua 的故障策略。
			amount := int64(size)
			if q.Headers.Get("Content-Encoding") != "" {
				amount += int64(p.BodyKB) * 1024
			}
			if !w.reserve(amount) {
				w.overloads.Add(1)
				return
			}
			defer w.reserved.Add(-amount)
			q.Body = make([]byte, size)
			if _, err = io.ReadFull(r, q.Body); err != nil {
				return
			}
		}
	}
	start := time.Now()
	if challenge := q.Headers.Get("X-Zjp-Challenge"); challenge != "" && p.Mode == "block" {
		if proof := e.solveChallenge(q, start, challenge); proof != "" {
			fmt.Fprintln(conn, "verified-browser", proof)
		} else {
			fmt.Fprintln(conn, "invalid")
		}
		return
	}
	if q.Headers.Get("X-Zjp-Captcha") != "" && p.Mode == "block" && e.captchaEnabled {
		if proof := e.solve(q, start); proof != "" {
			fmt.Fprintln(conn, "verified", proof)
		} else {
			fmt.Fprintln(conn, "invalid")
		}
		return
	}
	d := e.Evaluate(q, start)
	d.Event.Revision = uint(n)
	d.Event.RequestID = v.Get("rid")
	w.mu.Lock()
	w.lastMicros = d.Event.LatencyUS
	w.durations[w.checks%len(w.durations)] = w.lastMicros
	w.checks++
	w.metrics.record(start, d)
	if snap := w.cache[uint(n)]; snap != nil {
		snap.record(q, d, start)
	}
	w.mu.Unlock()
	if d.Event.Outcome != "allow" {
		d.Event.ID = rand.Text()
	}
	w.enqueue(d.Event)
	if d.Mitigation != "" {
		payload := d.Proof
		if d.Mitigation == "captcha" {
			payload = d.Captcha
		}
		if payload == "" {
			payload = "-"
		}
		fmt.Fprintln(conn, "verify", d.Mitigation, d.Event.ID, payload)
	} else if d.Code == 0 && (p.ResponseHeaders || p.ResponseKB > 0) {
		fmt.Fprintln(conn, p.scanDirective())
	} else {
		fmt.Fprintf(conn, "%d %s\n", d.Code, d.Event.ID)
	}
}

func Serve(ctx context.Context, data, socket string) error {
	if socket == "" || !filepath.IsAbs(socket) {
		return ErrInvalid
	}
	s, err := Open(data)
	if err != nil {
		return err
	}
	defer s.Close()
	w := &worker{stream: newStream(s), cache: map[uint]*snapshot{}}
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		return err
	}
	if st, err := os.Lstat(socket); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return ErrInvalid
		}
		if c, err := net.DialTimeout("unix", socket, time.Second); err == nil {
			c.Close()
			return ErrInvalid
		}
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	// 预热最后一次已发布版本，重启时第一批请求不重复编译。
	if revision, _, err := s.current(); err == nil && revision != 0 {
		if _, release, err := w.acquire(revision); err == nil {
			release()
		} else {
			w.stream.failures.Add(1)
		}
	}
	stopWrites, drained := make(chan struct{}), make(chan struct{})
	go func() { w.stream.run(stopWrites); close(drained) }()
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		close(stopWrites)
		<-drained
		for _, v := range w.cache {
			v.e.Close()
		}
	}()
	slots := make(chan struct{}, min(64, max(8, runtime.GOMAXPROCS(0)*4)))
	for {
		conn, err := ln.Accept()
		if err != nil {
			return ctx.Err()
		}
		slots <- struct{}{}
		wg.Go(func() { defer func() { <-slots }(); w.handle(conn) })
	}
}

const bodyBudget = 128 << 20

func (w *worker) reserve(amount int64) bool {
	for {
		used := w.reserved.Load()
		if amount > bodyBudget-used {
			return false
		}
		if w.reserved.CompareAndSwap(used, used+amount) {
			return true
		}
	}
}
