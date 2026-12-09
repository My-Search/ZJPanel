package browser

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
)

// diagLog 单个标签页的控制台/JS 异常/网络失败环。事件由 chromedp 的 target
// 读循环回调，回调里只做加锁追加，绝不发起 CDP 调用（会互相等待）。
type diagLog struct {
	mu       sync.Mutex
	items    []diagItem
	requests map[network.RequestID]reqInfo
}

type diagItem struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"` // console | exception | network
	Level    string    `json:"level,omitempty"`
	Text     string    `json:"text,omitempty"`
	URL      string    `json:"url,omitempty"`
	Line     int64     `json:"line,omitempty"`
	Status   int64     `json:"status,omitempty"`
	Method   string    `json:"method,omitempty"`
	MimeType string    `json:"mimeType,omitempty"`
	OK       bool      `json:"ok"`
}

type reqInfo struct {
	URL    string
	Method string
}

func newDiagLog() *diagLog {
	return &diagLog{requests: map[network.RequestID]reqInfo{}}
}

func (d *diagLog) push(it diagItem) {
	d.mu.Lock()
	d.items = append(d.items, it)
	if len(d.items) > maxLogItems {
		d.items = append([]diagItem{}, d.items[len(d.items)-maxLogItems:]...)
	}
	d.mu.Unlock()
}

func (d *diagLog) onEvent(ev any) {
	switch e := ev.(type) {
	case *runtime.EventConsoleAPICalled:
		parts := make([]string, 0, len(e.Args))
		for _, a := range e.Args {
			if s := remoteText(a); s != "" {
				parts = append(parts, s)
			}
		}
		d.push(diagItem{
			At: time.Now(), Kind: "console", Level: string(e.Type),
			Text: clipText(strings.TrimSpace(strings.Join(parts, " ")), 800), OK: true,
		})
	case *runtime.EventExceptionThrown:
		det := e.ExceptionDetails
		text := ""
		url := ""
		line := int64(0)
		if det != nil {
			text = det.Text
			if det.Exception != nil {
				if s := remoteText(det.Exception); s != "" {
					text = s
				}
			}
			url = det.URL
			line = det.LineNumber + 1
		}
		d.push(diagItem{At: time.Now(), Kind: "exception", Level: "error", Text: clipText(text, 1200), URL: clipText(url, 500), Line: line})
	case *log.EventEntryAdded:
		if e.Entry == nil || e.Entry.Level == log.EntryLevelVerbose {
			return
		}
		d.push(diagItem{
			At: time.Now(), Kind: "console", Level: string(e.Entry.Level),
			Text: clipText(e.Entry.Text, 800), URL: clipText(e.Entry.URL, 500), Line: e.Entry.LineNumber,
			OK: e.Entry.Level != log.EntryLevelError,
		})
	case *network.EventRequestWillBeSent:
		if e.Request == nil || strings.HasPrefix(e.Request.URL, "data:") {
			return
		}
		d.mu.Lock()
		if len(d.requests) > 600 {
			d.requests = map[network.RequestID]reqInfo{}
		}
		d.requests[e.RequestID] = reqInfo{URL: e.Request.URL, Method: e.Request.Method}
		d.mu.Unlock()
	case *network.EventResponseReceived:
		if e.Response == nil {
			return
		}
		d.mu.Lock()
		req := d.requests[e.RequestID]
		delete(d.requests, e.RequestID)
		d.mu.Unlock()
		url := e.Response.URL
		if url == "" {
			url = req.URL
		}
		d.push(diagItem{
			At: time.Now(), Kind: "network", Level: "info",
			Text: e.Response.StatusText, URL: clipText(url, 1000), Status: e.Response.Status,
			Method: req.Method, MimeType: e.Response.MimeType,
			OK: e.Response.Status > 0 && e.Response.Status < 400,
		})
	case *network.EventLoadingFailed:
		d.mu.Lock()
		req := d.requests[e.RequestID]
		delete(d.requests, e.RequestID)
		d.mu.Unlock()
		d.push(diagItem{
			At: time.Now(), Kind: "network", Level: "error",
			Text: clipText(e.ErrorText, 500), URL: clipText(req.URL, 1000), Method: req.Method,
		})
	}
}

// summary 统计当前环内的控制台条数、错误数、网络条数与失败数。
func (d *diagLog) summary() (console, errs, networkCnt, failures int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, it := range d.items {
		switch it.Kind {
		case "console":
			console++
			if it.Level == "error" || it.Level == "assert" {
				errs++
			}
		case "exception":
			errs++
		case "network":
			networkCnt++
			if !it.OK {
				failures++
			}
		}
	}
	return
}

func (d *diagLog) snapshot(limit int) map[string]any {
	if limit <= 0 {
		limit = 100
	}
	if limit > maxLogItems {
		limit = maxLogItems
	}
	d.mu.Lock()
	start := len(d.items) - limit
	if start < 0 {
		start = 0
	}
	items := append([]diagItem{}, d.items[start:]...)
	d.mu.Unlock()
	console, errs, networkCnt, failures := d.summary()
	return map[string]any{
		"items": items,
		"summary": map[string]any{
			"console": console, "errors": errs,
			"network": networkCnt, "failures": failures,
		},
	}
}

func (d *diagLog) clear() {
	d.mu.Lock()
	d.items = nil
	d.requests = map[network.RequestID]reqInfo{}
	d.mu.Unlock()
}

func clipText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len([]rune(s)) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}

func remoteText(o *runtime.RemoteObject) string {
	if o == nil {
		return ""
	}
	if len(o.Value) > 0 {
		var v any
		if err := json.Unmarshal([]byte(o.Value), &v); err == nil {
			switch x := v.(type) {
			case string:
				return x
			case nil:
				return "null"
			default:
				if b, err := json.Marshal(x); err == nil {
					return string(b)
				}
			}
		}
	}
	if o.UnserializableValue != "" {
		return string(o.UnserializableValue)
	}
	if o.Description != "" {
		return o.Description
	}
	return string(o.Type)
}
