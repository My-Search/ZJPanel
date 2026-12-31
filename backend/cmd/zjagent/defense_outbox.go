package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"sync"
	"time"

	"zjpanel/backend/internal/agentproto"
)

// 每批只允许一个未确认批次。丢回执时原 UID 重传，面板事务提交后才 ACK。
// 网络阻塞绝不持有队列锁，追加和确认压缩同锁，确认不会移除并发追加的记录。
const spoolMax = 2048
const spoolBytes = 8 << 20

type defenseOutbox struct {
	mu                       sync.Mutex
	loaded, online, reliable bool
	rows                     []json.RawMessage
	size                     int
	batch                    string
	n                        int
	sent                     time.Time
	lost                     uint64
	wake                     chan struct{}
}

func eventID() string { var id [16]byte; _, _ = rand.Read(id[:]); return hex.EncodeToString(id[:]) }
func (q *defenseOutbox) load() {
	if q.loaded {
		return
	}
	b, err := os.ReadFile(spoolPath)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	q.loaded = true
	// 中断写入可能留下完整但没有换行的末条记录，必须先补齐才能继续追加。
	changed := len(b) > 0 && b[len(b)-1] != '\n'
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var e agentproto.Event
		if len(line) > 64<<10 || json.Unmarshal(line, &e) != nil || e.Kind == "" {
			changed = true
			q.lost++
			continue
		}
		// 兼容没有 UID 的旧文件，也修复长度不合法、会导致面板拒收整批的 ID。
		if len(e.UID) != 32 {
			e.UID = eventID()
			line, _ = json.Marshal(e)
			changed = true
		}
		q.rows = append(q.rows, line)
		q.size += len(line) + 1
	}
	if changed {
		if err := q.rewrite(q.rows); err != nil {
			q.lost++
		}
	}
}
func (q *defenseOutbox) rewrite(rows []json.RawMessage) error {
	var buf bytes.Buffer
	for _, r := range rows {
		buf.Write(r)
		buf.WriteByte('\n')
	}
	return writePrivate(spoolPath, buf.Bytes())
}
func (q *defenseOutbox) signal() {
	if q.wake == nil {
		q.wake = make(chan struct{}, 1)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (q *defenseOutbox) open(reliable bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.load()
	q.online = true
	q.reliable = reliable
	q.signal()
}
func (q *defenseOutbox) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.online = false
	q.batch = ""
	q.n = 0
}
func (q *defenseOutbox) stats() (int, uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.load()
	return len(q.rows), q.lost
}

// 队列满时，淘汰足够多的普通记录并把新事件一次性落盘。保留在途前缀；
// 如果腾不出空间或写入失败，原队列不变，不能既丢旧事件又丢新告警。
func (q *defenseOutbox) replaceWhenFull(event json.RawMessage, info bool) bool {
	size := q.size + len(event) + 1
	dropped := 0
	full := func() bool { return len(q.rows)-dropped >= spoolMax || size > spoolBytes }
	drop := func(row json.RawMessage) {
		size -= len(row) + 1
		dropped++
	}
	rows := make([]json.RawMessage, 0, len(q.rows)+1)
	for i, row := range q.rows {
		if i >= q.n && full() && bytes.Contains(row, []byte(`"severity":"info"`)) {
			drop(row)
			continue
		}
		rows = append(rows, row)
	}
	// 普通记录不足时，仅告警可替换最早的未发送告警。
	first := q.n
	for !info && full() && first < len(rows) {
		drop(rows[first])
		first++
	}
	if full() {
		return false
	}
	rows = append(rows[:q.n], rows[first:]...)
	rows = append(rows, event)
	if err := q.rewrite(rows); err != nil {
		return false
	}
	q.rows, q.size = rows, size
	q.lost += uint64(dropped)
	return true
}

func (c *client) emitEvent(ev map[string]any) {
	if _, ok := ev["time"]; !ok {
		ev["time"] = time.Now().UTC()
	}
	ev["uid"] = eventID()
	b, err := json.Marshal(ev)
	q := &c.outbox
	q.mu.Lock()
	defer q.mu.Unlock()
	q.load()
	if err != nil || !q.loaded || len(b) > 64<<10 {
		q.lost++
		return
	}
	if len(q.rows) >= spoolMax || q.size+len(b)+1 > spoolBytes {
		if !q.replaceWhenFull(b, ev["severity"] == "info") {
			q.lost++
			return
		}
		q.signal()
		return
	}
	f, err := os.OpenFile(spoolPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		q.lost++
		return
	}
	_, err = f.Write(append(b, '\n'))
	if closeErr := f.Close(); err != nil || closeErr != nil {
		q.lost++
		return
	}
	q.rows = append(q.rows, b)
	q.size += len(b) + 1
	q.signal()
}

func (c *client) ackEvents(batch string) {
	q := &c.outbox
	q.mu.Lock()
	defer q.mu.Unlock()
	if batch == "" || batch != q.batch {
		return
	}
	if err := q.rewrite(q.rows[q.n:]); err != nil {
		return
	}
	for _, row := range q.rows[:q.n] {
		q.size -= len(row) + 1
	}
	clear(q.rows[:q.n])
	q.rows = q.rows[q.n:]
	q.batch = ""
	q.n = 0
	if len(q.rows) > 0 {
		q.signal()
	}
}

func (c *client) flushSpool() {
	q := &c.outbox
	q.mu.Lock()
	q.load()
	if !q.online || len(q.rows) == 0 || (q.batch != "" && time.Since(q.sent) < 15*time.Second) {
		q.mu.Unlock()
		return
	}
	reliable := q.reliable
	if q.batch == "" {
		q.batch = eventID()
		q.n = min(32, len(q.rows))
		if !reliable {
			q.n = 1
		}
	}
	batch := q.batch
	rows := append([]json.RawMessage{}, q.rows[:q.n]...)
	q.sent = time.Now()
	q.mu.Unlock()
	if reliable {
		_ = c.send(map[string]any{"type": "defense_batch", "batch": batch, "events": rows})
		return
	}
	// 旧面板不懂 ACK，仅发送成功才去掉当前记录。
	if c.send(map[string]any{"type": "event", "event": rows[0]}) == nil {
		c.ackEvents(batch)
	}
}
func (c *client) deliverEvents(ctx context.Context) {
	q := &c.outbox
	q.mu.Lock()
	q.signal()
	wake := q.wake
	q.mu.Unlock()
	tk := time.NewTicker(5 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-tk.C:
		}
		if ctx.Err() != nil {
			return
		}
		c.flushSpool()
	}
}
