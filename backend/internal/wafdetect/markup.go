package wafdetect

import (
	"io"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// articleEmbed 只降低普通排版文本中独立 HTTPS 嵌入的置信度，不是 HTML 清洗器。
// 必须读完整个字段。额外的属性、可执行标签、解析失败都保留原 XSS 判定。
func articleEmbed(value string) bool {
	if !strings.Contains(value, "<iframe") {
		return false
	}
	z := html.NewTokenizer(strings.NewReader(value))
	var text, frame, inside bool
	for {
		switch z.Next() {
		case html.ErrorToken:
			return z.Err() == io.EOF && text && frame && !inside
		case html.TextToken:
			if strings.TrimSpace(string(z.Text())) != "" {
				if inside {
					return false
				}
				text = true
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			switch tag.Data {
			case "p", "br", "b", "i", "em", "strong":
				if inside || len(tag.Attr) != 0 {
					return false
				}
			case "iframe":
				if tag.Type == html.EndTagToken && inside && len(tag.Attr) == 0 {
					inside = false
					continue
				}
				if tag.Type != html.StartTagToken || inside || len(tag.Attr) != 1 || tag.Attr[0].Key != "src" {
					return false
				}
				u, err := url.Parse(tag.Attr[0].Val)
				if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
					return false
				}
				frame, inside = true, true
			default:
				return false
			}
		default:
			return false
		}
	}
}
