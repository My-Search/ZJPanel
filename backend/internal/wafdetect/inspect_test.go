package wafdetect

import (
	"slices"
	"testing"
)

func TestInspectExceptionScope(t *testing.T) {
	const uri = "/edit%6Fr?ticket%5Bmessage%5D=1%27+OR+1%3D1--"
	x := Exception{Site: "a.example.org", Method: "POST", Path: "/editor", Rule: SQLi, Arg: "ticket[message]", Location: "query"}
	s := Scope{Site: x.Site, Method: x.Method, Path: LogPath(uri), Exceptions: Index([]Exception{x})}
	if got := slices.Collect(s.Inspect(uri, "")); len(got) != 0 {
		t.Fatal("精确匹配的字段未豁免")
	}
	for _, field := range []string{"site", "path", "method", "rule", "arg", "location"} {
		other := x
		switch field {
		case "site":
			other.Site = "b.example.org"
		case "path":
			other.Path += "/"
		case "method":
			other.Method = "GET"
		case "rule":
			other.Rule = XSS
		case "arg":
			other.Arg = "ticket[title]"
		case "location":
			other.Location = "form"
		}
		s.Exceptions = Index([]Exception{other})
		hits := slices.Collect(s.Inspect(uri, ""))
		if len(hits) != 1 || hits[0].Rule != SQLi || hits[0].Weak || hits[0].Param != x.Arg {
			t.Errorf("例外不应跨 %s 生效", field)
		}
	}
}

func TestInspectPreservesFieldBoundaries(t *testing.T) {
	s := Scope{Method: "POST", Path: "/editor"}
	// 编码后的分隔符属于字段内容，不应被拆成新的命令参数；重复的同名参数逐一检测。
	hits := slices.Collect(s.Inspect("/editor.php?note=cmd%3Dlist%26cmd%3Dwhoami&q=sleep%281%29", "q=hello&q=1%27+OR+1%3D1--"))
	if len(hits) != 2 || !hits[0].Weak || hits[1].Weak || hits[0].Rule != SQLi || hits[1].Rule != SQLi {
		t.Fatal("弱信号不应吞掉同名字段的高置信证据")
	}
	if got := decode("C%2B%2B+%252B", true); got != "C++ +" {
		t.Errorf("解码丢失字面加号: %q", got)
	}
}

func TestSensitivePathConfidence(t *testing.T) {
	for _, tt := range []struct {
		path string
		weak bool
	}{
		{"/docs/.env.example", true},
		{"/.ssh/id_rsa.pub", true},
		{"/.ssh/id_rsa", false},
		{"/.ssh/authorized_keys", false},
	} {
		s := Scope{Method: "GET", Path: tt.path}
		hits := slices.Collect(s.Inspect(tt.path, ""))
		if len(hits) != 1 || hits[0].Rule != SensitivePath || hits[0].Weak != tt.weak {
			t.Errorf("%s: 敏感文件的判定不能被父目录遮蔽", tt.path)
		}
	}
	for _, name := range []string{"/.env.sample", "/.env.example", "/.env.local"} {
		if ProbeTarget(name) != ProbeTarget("/.env") {
			t.Errorf("%s: 同一配置文件的变体不算独立探测目标", name)
		}
	}
}

func TestLogPath(t *testing.T) {
	for uri, want := range map[string]string{
		"/a//b/../c/?query=x": "/a/c/",
		"/editor/%2e":         "/editor/",
		"/docs/.../index":     "/docs/.../index",
		"/%252F":              "/%2F",
		"/C++":                "/C++",
	} {
		if got := LogPath(uri); got != want {
			t.Errorf("LogPath(%q) = %q, want %q", uri, got, want)
		}
	}
}
