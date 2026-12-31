// Command uitypes 从面板公开的 JSON 类型生成 TypeScript。只读取源码，不链接面板、插件或嵌入产物。
// 在 backend 下执行 go run ./cmd/uitypes [-check]。
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"reflect"
	"strings"
)

// 白名单：不要把数据库模型的所有字段当作列表 API 的返回值。
type schema struct {
	file, name, alias string
	fields            string // 只投影 HTTP 列表实际使用的字段；空表示完整的 JSON DTO
}

var schemas = []schema{
	{"model/model", "CertRun", "CertRun", ""},
	{"sitecheck/sitecheck", "CheckPoint", "CheckPoint", ""},
	{"metrics/metrics", "Disk", "Disk", ""},
	{"metrics/metrics", "Snapshot", "PanelMetrics", ""},
	{"agentproto/proto", "Port", "HostPort", ""},
	{"agentproto/proto", "Metrics", "HostMetrics", ""},
	{"model/model", "SshHost", "HostFields", "id name host port username authType local group tags claimed agentStatus agentVersion agentProto osArch remoteIp agentLastSeen os osName osVersion kernel deviceModel cpuModel cores hostname agentCaps meshIp netAddrs onPanelHost panelHostOverride tunnelEnabled tunnelStatus tunnelName tunnelError"},
	{"model/model", "Site", "SiteFields", "id domain type upstream root ssl advanced sslCertPath sslKeyPath maintenance remark composeProjectId composeFile certTaskId createdAt"},
	{"model/model", "CertInfo", "CertInfo", ""},
	{"sitecheck/sitecheck", "Info", "ProbeInfo", ""},
	{"security/security", "Snapshot", "SecurityOverview", "time active level health rps"},
	{"docker/stats", "ContainerStat", "ContainerStat", ""},
	{"compose/compose", "ServiceInfo", "ServiceInfo", ""},
	{"compose/files", "ComposeFileInfo", "ComposeFileInfo", ""},
	{"compose/decl", "DeclSite", "DeclSite", ""},
	{"compose/decl", "DeclFile", "DeclFile", ""},
	{"compose/compose", "ProjectInfo", "ProjectInfo", ""},
	{"compose/compose", "AppStatusChange", "AppStatusChange", ""},
	{"compose/compose", "AllGoodResult", "AllGoodResult", ""},
	{"compose/adopt", "AdoptCandidate", "AdoptCandidate", ""},
	{"compose/adopt", "PortSuggestion", "PortSuggestion", ""},
	{"compose/jobs", "JobView", "JobView", ""},
}

// 未支持的编码必须显式处理，不回落 any；切片可能为 nil，指针只有 omitempty 才可省略。
func tsType(pkg string, expr ast.Expr, omit bool) string {
	null := " | null"
	if omit {
		null = ""
	}
	switch v := expr.(type) {
	case *ast.Ident:
		switch v.Name {
		case "string":
			return "string"
		case "bool":
			return "boolean"
		case "int", "uint", "int64", "uint64", "float64", "float32":
			return "number"
		}
		for _, s := range schemas {
			if strings.HasPrefix(s.file, pkg+"/") && v.Name == s.name {
				return s.alias
			}
		}
	case *ast.StarExpr:
		return tsType(pkg, v.X, false) + null
	case *ast.ArrayType:
		if v.Len == nil {
			return "Array<" + tsType(pkg, v.Elt, false) + ">" + null
		}
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "time" && v.Sel.Name == "Time" {
			return "string"
		}
	}
	panic(fmt.Sprintf("尚未支持的 JSON 类型: %s.%s", pkg, expr))
}

func generate() []byte {
	var out bytes.Buffer
	out.WriteString("// 由 go run ./cmd/uitypes 生成，禁止手改。\n")
	for _, s := range schemas {
		file, err := parser.ParseFile(token.NewFileSet(), "internal/"+s.file+".go", nil, 0)
		if err != nil {
			log.Fatal(err)
		}
		fields := map[string]bool{}
		for _, k := range strings.Fields(s.fields) {
			fields[k] = true
		}
		var def *ast.StructType
		ast.Inspect(file, func(n ast.Node) bool {
			if t, ok := n.(*ast.TypeSpec); ok && t.Name.Name == s.name {
				def, _ = t.Type.(*ast.StructType)
			}
			_, fn := n.(*ast.FuncDecl)
			return !fn
		})
		if def == nil {
			log.Fatalf("%s: 找不到 %s", s.file, s.name)
		}
		fmt.Fprintf(&out, "\nexport interface %s {\n", s.alias)
		for _, f := range def.Fields.List {
			if f.Tag == nil {
				continue
			}
			name, options, _ := strings.Cut(reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Get("json"), ",")
			if name == "" || name == "-" || s.fields != "" && !fields[name] {
				continue
			}
			delete(fields, name)
			omit := strings.Contains(","+options+",", ",omitempty,")
			key := name
			if omit {
				key += "?"
			}
			fmt.Fprintf(&out, "  %s: %s\n", key, tsType(file.Name.Name, f.Type, omit))
		}
		if len(fields) > 0 {
			log.Fatalf("%s: 公开字段缺失 %v", s.name, fields)
		}
		out.WriteString("}\n")
	}
	return out.Bytes()
}

func main() {
	check := flag.Bool("check", false, "仅检查契约与已提交文件一致")
	flag.Parse()
	const target = "../frontend/src/api/generated.ts"
	data := generate()
	if *check {
		got, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(data, got) {
			log.Fatal("前端接口类型未同步，请运行 npm run contracts")
		}
		return
	}
	if err := os.WriteFile(target, data, 0644); err != nil {
		log.Fatal(err)
	}
}
