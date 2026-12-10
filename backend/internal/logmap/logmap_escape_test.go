package logmap

import "testing"

// nginx log_format 默认 escape=default 会把字段内的 " 写成 \"。
// 旧正则用 [^"]* 会在 \" 处截断整行，导致带裸引号的 URI/UA 整行被丢弃
// （WAF/CC/爆破检测全部绕过）。这里锁住两种格式的解析结果。
func TestParseLineEscapedQuoteInRequest(t *testing.T) {
	line := `1.2.3.4 - - [10/Dec/2026:11:00:00 +0800] "GET /?q=\"><svg/onload=alert(1)> HTTP/1.1" 200 5 "-" "curl/8" srv=example.com`
	e, ok := parseLine(line)
	if !ok {
		t.Fatal("含转义引号的行必须能解析，否则请求地图与安全统计会静默漏掉该类请求")
	}
	if want := `/?q="><svg/onload=alert(1)>`; e.Path != want {
		t.Fatalf("path = %q, want %q", e.Path, want)
	}
	if e.IP != "1.2.3.4" || e.Status != 200 || e.Site != "example.com" {
		t.Fatalf("unexpected entry: %+v", e)
	}
}

func TestParseLineEscapedQuoteInUAAndReferer(t *testing.T) {
	line := `5.6.7.8 - - [10/Dec/2026:11:00:00 +0800] "GET /x HTTP/1.1" 200 1 "http://r/\"a" "UA \"q\""`
	e, ok := parseLine(line)
	if !ok {
		t.Fatal("UA/Referer 含转义引号时必须能解析")
	}
	if e.Referer != `http://r/"a` {
		t.Fatalf("referer = %q", e.Referer)
	}
	if e.UA != `UA "q"` {
		t.Fatalf("ua = %q", e.UA)
	}
	if e.Site != "default" {
		t.Fatalf("site = %q, want default", e.Site)
	}
}

// combined 格式（没有 srv= 尾巴）必须继续工作：已部署的旧站点可能不是 zjp 格式。
func TestParseLineCombinedLegacy(t *testing.T) {
	line := `5.6.7.8 - bob [10/Dec/2026:11:00:00 +0800] "POST /api HTTP/1.1" 201 - "-" "-"`
	e, ok := parseLine(line)
	if !ok {
		t.Fatal("combined 格式必须继续解析")
	}
	if e.Method != "POST" || e.Path != "/api" || e.Status != 201 || e.Bytes != 0 {
		t.Fatalf("unexpected entry: %+v", e)
	}
	if e.Site != "default" {
		t.Fatalf("site = %q, want default", e.Site)
	}
}

// 不完整的行必须明确失败，不能被当成有效条目（否则统计被污染）。
func TestParseLineRejectsTruncated(t *testing.T) {
	if _, ok := parseLine(`1.2.3.4 - - [x] "GET / HTTP/1.1" 200 5`); ok {
		t.Fatal("缺字段的行不应解析成功")
	}
}

// nginx 的 \xHH 转义（escape=default 对非可打印字符）要还原成 UTF-8。
func TestLogUnescapeHexUTF8(t *testing.T) {
	if got := logUnescape(`\xE4\xB8\xAD`); got != "中" {
		t.Fatalf("logUnescape = %q, want 中", got)
	}
	if got := logUnescape("plain"); got != "plain" {
		t.Fatalf("无转义字符时必须原样返回，got %q", got)
	}
}