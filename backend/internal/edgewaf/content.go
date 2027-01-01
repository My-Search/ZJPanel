package edgewaf

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"zjpanel/backend/internal/wafdetect"
)

const (
	maxDepth      = 32
	maxFields     = 2048
	fieldUnits    = 4       // 普通字段的解析预算；同名数组内的数值、布尔和 null 只占一个单位。
	maxFieldBytes = 1 << 20 // 支持默认正文上限内的单篇文章，另受 BodyKB 和判定时间约束。
)

// 路径中的 . 和 [] 只由遍历器生成。无法无歧义表示的业务键仍检查值，但不生成例外。
func fieldPath(parent, key string) string {
	if parent == "\x00" || key == "" || strings.ContainsAny(key, ".[]\x00") || len(key)+len(parent) > 159 {
		return "\x00"
	}
	if parent == "" {
		return key
	}
	return parent + "." + key
}

// 按 token 流保留重复键、数组层级，不将请求反序列化为无界的 map。
func (in *inspection) jsonBody(data []byte) string {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var visit func(string, int) string
	visit = func(path string, depth int) string {
		if depth > maxDepth || in.overBudget() {
			return "complexity"
		}
		token, err := d.Token()
		if err != nil {
			return "parse"
		}
		// 数值数组不重复解析字段名，也不含可执行文本；仍逐项检查操作符和访问条件。
		units := fieldUnits
		switch token.(type) {
		case json.Number, bool, nil:
			if strings.HasSuffix(path, "[]") {
				units = 1
			}
		}
		if !in.consume(units) {
			return "complexity"
		}
		switch token {
		case json.Delim('{'):
			for d.More() {
				k, err := d.Token()
				key, ok := k.(string)
				if err != nil || !ok {
					return "parse"
				}
				if err := visit(fieldPath(path, key), depth+1); err != "" {
					return err
				}
			}
			if _, err = d.Token(); err != nil {
				return "parse"
			}
		case json.Delim('['):
			if path != "\x00" {
				path += "[]"
			}
			for d.More() {
				if err := visit(path, depth+1); err != "" {
					return err
				}
			}
			if _, err = d.Token(); err != nil {
				return "parse"
			}
		default:
			var v string
			switch x := token.(type) {
			case string:
				v = x
			case json.Number:
				v = x.String()
			case bool:
				if x {
					v = "true"
				} else {
					v = "false"
				}
			case nil:
				v = "null"
			}
			return in.field(wafdetect.Field{Location: "json", Name: path, Value: v})
		}
		return ""
	}
	return visit("", 0)
}

// 只识别 DTD 中的声明和外部标识符，不把 identity、system 等合法元素名当作关键字。
var (
	entityDeclaration = regexp.MustCompile(`(?i)<!ENTITY[\t\r\n ]+`)
	externalDTD       = regexp.MustCompile(`(?i)^DOCTYPE\s+[^\s\[]+\s+(?:SYSTEM|PUBLIC)\s+['"]`)
)

// encoding/xml 从不解析外部资源。遇到含实体声明的 DTD 只登记证据，不尝试展开。
func (in *inspection) xmlBody(data []byte) string {
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []string
	root := false
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) && root && len(stack) == 0 {
			return ""
		}
		if err != nil {
			return "parse"
		}
		if !in.step() {
			return "complexity"
		}
		switch v := token.(type) {
		case xml.StartElement:
			if len(stack) >= maxDepth {
				return "complexity"
			}
			if len(stack) == 0 {
				if root {
					return "parse"
				}
				root = true
			}
			stack = append(stack, v.Name.Local)
			for _, attr := range v.Attr {
				if !in.step() {
					return "complexity"
				}
				if reason := in.field(wafdetect.Field{Location: "xml", Name: strings.Join(stack, "/") + "/:" + attr.Name.Local, Value: attr.Value}); reason != "" {
					return reason
				}
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.Directive:
			declaresEntity := entityDeclaration.Match(v)
			if declaresEntity || externalDTD.Match(v) {
				in.partial = true // 不展开 DTD，也不把余下的 XML 计为已检查。
				in.signal(wafdetect.Match{Rule: wafdetect.XXE, Location: "xml", Weak: !declaresEntity}, true)
				return ""
			}
		case xml.CharData:
			if len(bytes.TrimSpace(v)) == 0 {
				continue
			}
			if len(stack) == 0 {
				return "parse"
			}
			if reason := in.field(wafdetect.Field{Location: "xml", Name: strings.Join(stack, "/"), Value: string(v)}); reason != "" {
				return reason
			}
		}
	}
}

func (in *inspection) headers(h http.Header) string {
	for _, key := range []string{"Host", "Content-Length", "Transfer-Encoding", "Content-Type", "Content-Encoding", "Authorization"} {
		if len(h.Values(key)) > 1 {
			in.signal(wafdetect.Match{Rule: wafdetect.Protocol, Location: "header", Param: key}, true)
		}
	}
	if h.Get("Transfer-Encoding") != "" && h.Get("Content-Length") != "" {
		in.signal(wafdetect.Match{Rule: wafdetect.Protocol, Location: "header"}, true)
	}
	for key, values := range h {
		for _, v := range values {
			if !in.step() {
				return "complexity"
			}
			// 身份凭据既不做内容启发式检测，也不作为取证字段保存。显式访问条件仍可检查。
			key = http.CanonicalHeaderKey(key)
			switch key {
			case "Cookie", "Authorization", "Proxy-Authorization":
				in.matchField(wafdetect.Field{Location: "header", Name: key, Value: v})
				continue
			}
			if strings.ContainsAny(v, "\r\n\x00") {
				in.signal(wafdetect.Match{Rule: wafdetect.Protocol, Location: "header", Param: key}, true)
			}
			if reason := in.field(wafdetect.Field{Location: "header", Name: key, Value: v}); reason != "" {
				return reason
			}
		}
	}
	for _, line := range h.Values("Cookie") {
		for pair := range strings.SplitSeq(line, ";") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			if !in.step() {
				return "complexity"
			}
			cookies, err := http.ParseCookie(pair)
			if err != nil || len(cookies) != 1 {
				in.signal(wafdetect.Match{Rule: wafdetect.Protocol, Location: "cookie", Weak: true}, true)
				continue
			}
			c := cookies[0]
			if reason := in.field(wafdetect.Field{Location: "cookie", Name: c.Name, Value: c.Value}); reason != "" {
				return reason
			}
		}
	}
	return ""
}

var executableContent = regexp.MustCompile(`(?i)<\?php\s|<%@\s*page\b`)

func inspectFiles(q Request, p Profile) string { return (&inspection{profile: p}).files(q) }
func (in *inspection) files(q Request) string {
	p := in.profile
	value := q.Headers.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(value), "multipart/") {
		return ""
	}
	_, params, err := mime.ParseMediaType(value)
	if err != nil || params["boundary"] == "" {
		return "parse"
	}
	r := multipart.NewReader(bytes.NewReader(q.Body), params["boundary"])
	count := 0
	for parts := 0; parts < 1024; parts++ {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			return ""
		}
		if err != nil {
			return "parse"
		}
		name := part.FileName()
		if name == "" {
			if p.enhanced() || in.needs["multipart"] {
				if !in.step() {
					in.issueMode("complexity", p.timeoutMode())
					continue
				}
				v, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
				if err != nil {
					return "parse"
				}
				if reason := in.field(wafdetect.Field{Location: "multipart", Name: part.FormName(), Value: string(v)}); reason != "" {
					// 扩展字段超限不应跳过后续文件的强制上传策略。
					in.contentIssue(reason)
				}
			}
			continue
		}
		count++
		if p.Files >= 0 && count > p.Files {
			return "file_count"
		}
		ext := strings.TrimPrefix(filepath.Ext(name), ".")
		if len(p.Extensions) > 0 && !slices.ContainsFunc(p.Extensions, func(t string) bool { return strings.EqualFold(t, ext) }) {
			return "file_type"
		}
		if p.FileKB > 0 || p.enhanced() || len(p.MimeTypes) > 0 {
			prefix, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				return "parse"
			}
			n, err := io.Copy(io.Discard, part)
			if err != nil {
				return "parse"
			}
			if p.FileKB > 0 && n+int64(len(prefix)) > int64(p.FileKB)*1024 {
				return "file_size"
			}
			detected, _, _ := mime.ParseMediaType(http.DetectContentType(prefix))
			if len(p.MimeTypes) > 0 && !slices.Contains(p.MimeTypes, detected) {
				return "file_mime"
			}
			if p.enhanced() {
				declared, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
				mismatch := strings.HasPrefix(declared, "image/") && !strings.HasPrefix(detected, "image/") && declared != "image/svg+xml"
				active := executableContent.Match(prefix) || bytes.HasPrefix(prefix, []byte("\x7fELF")) || bytes.HasPrefix(prefix, []byte("MZ"))
				if mismatch || active {
					in.signal(wafdetect.Match{Rule: wafdetect.Upload, Location: "file", Weak: !active || !mismatch}, true)
				}
			}
		}
	}
	return "parse"
}
