package worker

import (
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/traefik/yaegi/interp"
	"github.com/traefik/yaegi/stdlib"
	sdk "zjpanel/backend/sdk/plugin"
)

// Yaegi 跨解释器接口适配器：IValue 后按方法名字典序排列，方法字段前加 W。
type pluginAdapter struct {
	IValue      any
	WMeta       func() sdk.Meta
	WOnInit     func(sdk.Context) error
	WOnShutdown func()
}

func (p pluginAdapter) Meta() sdk.Meta             { return p.WMeta() }
func (p pluginAdapter) OnInit(c sdk.Context) error { return p.WOnInit(c) }
func (p pluginAdapter) OnShutdown()                { p.WOnShutdown() }

type dnsAdapter struct {
	IValue   any
	WCleanUp func(context.Context, string, string, string) error
	WPresent func(context.Context, string, string, string) error
}

func (d dnsAdapter) CleanUp(c context.Context, a, b, e string) error { return d.WCleanUp(c, a, b, e) }
func (d dnsAdapter) Present(c context.Context, a, b, e string) error { return d.WPresent(c, a, b, e) }

const sdkPath = "zjpanel/backend/sdk/plugin"

// 只导出值计算和请求/响应类型。禁止导入宿主包、全局客户端、文件系统或动态加载本机源码。
var packages = map[string]string{
	"fmt":           "Sprint Sprintf Sprintln Fprint Fprintf Fprintln Errorf",
	"net/http":      "ResponseWriter _ResponseWriter HandlerFunc Request Header Error StatusOK StatusCreated StatusNoContent StatusBadRequest StatusForbidden StatusNotFound StatusInternalServerError MethodGet MethodPost MethodPut MethodDelete",
	"io":            "ReadAll WriteString Reader _Reader Writer _Writer LimitReader EOF",
	"time":          "Now Parse Duration Time Unix Second Minute Hour RFC3339 RFC3339Nano",
	"context":       "Context Background TODO",
	"encoding/json": "Marshal MarshalIndent Unmarshal NewEncoder NewDecoder RawMessage Valid",
	"strings":       "", "strconv": "", "bytes": "", "errors": "", "math": "", "sort": "", "encoding/hex": "", "encoding/base64": "", "net/url": "", "regexp": "",
}

func exports() interp.Exports {
	// 键的格式是 <import path>/<package name>，不是单独的 import path。
	e := interp.Exports{sdkPath + "/plugin": {
		"Plugin": reflect.ValueOf((*sdk.Plugin)(nil)), "_Plugin": reflect.ValueOf((*pluginAdapter)(nil)),
		"DNSProvider": reflect.ValueOf((*sdk.DNSProvider)(nil)), "_DNSProvider": reflect.ValueOf((*dnsAdapter)(nil)),
		"Meta": reflect.ValueOf((*sdk.Meta)(nil)), "Context": reflect.ValueOf((*sdk.Context)(nil)),
		"Menu": reflect.ValueOf((*sdk.Menu)(nil)), "SettingDef": reflect.ValueOf((*sdk.SettingDef)(nil)),
		"FieldDef": reflect.ValueOf((*sdk.FieldDef)(nil)), "DeployArgs": reflect.ValueOf((*sdk.DeployArgs)(nil)),
		"MetaI18n": reflect.ValueOf((*sdk.MetaI18n)(nil)), "SettingI18n": reflect.ValueOf((*sdk.SettingI18n)(nil)),
		"InheritedMCP": reflect.ValueOf((*sdk.InheritedMCP)(nil)), "MCPToolOptions": reflect.ValueOf((*sdk.MCPToolOptions)(nil)),
		"MCPActionSpec": reflect.ValueOf((*sdk.MCPActionSpec)(nil)), "ErrExecTimeout": reflect.ValueOf(&sdk.ErrExecTimeout).Elem(),
		"ErrExecStopped": reflect.ValueOf(&sdk.ErrExecStopped).Elem(),
		"ReadFile":       reflect.ValueOf(sdk.ReadFile), "WriteFile": reflect.ValueOf(sdk.WriteFile), "Fetch": reflect.ValueOf(sdk.Fetch),
	}}
	for name, symbols := range packages {
		k := name + "/" + path.Base(name)
		if symbols == "" {
			e[k] = stdlib.Symbols[k]
			continue
		}
		e[k] = map[string]reflect.Value{}
		for _, s := range strings.Fields(symbols) {
			if v, ok := stdlib.Symbols[k][s]; ok {
				e[k][s] = v
			}
		}
	}
	return e
}

// 同一包多文件合并后一次求值，允许跨文件引用。限制检查在不执行源码的安装阶段也可使用。
func Source(files map[string]string) (string, error) {
	fset := token.NewFileSet()
	var names []string
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	merged := &ast.File{Name: ast.NewIdent("main")}
	var imports []ast.Spec
	aliases := map[string]string{}
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		if f.Name.Name != "main" {
			return "", fmt.Errorf("%s: package main", name)
		}
		for _, imp := range f.Imports {
			pkg, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return "", err
			}
			if _, ok := packages[pkg]; !ok && pkg != sdkPath {
				return "", fmt.Errorf("%s: import %q", name, pkg)
			}
			alias := path.Base(pkg)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "." || alias == "_" || aliases[alias] != "" && aliases[alias] != pkg {
				return "", fmt.Errorf("%s: import %s", name, alias)
			}
			if aliases[alias] == "" {
				imports = append(imports, imp)
				aliases[alias] = pkg
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if _, ok := n.(*ast.GoStmt); ok {
				err = fmt.Errorf("%s: go (use RegisterCron/SubscribeEvent)", name)
			}
			return err == nil
		})
		if err != nil {
			return "", err
		}
		for _, decl := range f.Decls {
			if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
				continue
			}
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && (fn.Name.Name == "init" || fn.Name.Name == "main") {
				return "", fmt.Errorf("%s: %s (use OnInit)", name, fn.Name)
			}
			merged.Decls = append(merged.Decls, decl)
		}
	}
	if len(imports) > 0 {
		merged.Decls = append([]ast.Decl{&ast.GenDecl{Tok: token.IMPORT, Specs: imports}}, merged.Decls...)
	}
	var code strings.Builder
	err := format.Node(&code, fset, merged)
	return code.String(), err
}

type noSource struct{}

func (noSource) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

func load(code string) (sdk.Plugin, error) {
	i := interp.New(interp.Options{SourcecodeFilesystem: noSource{}, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard})
	if err := i.Use(exports()); err != nil {
		return nil, err
	}
	if _, err := i.Eval(code); err != nil {
		return nil, err
	}
	v, err := i.Eval("main.New")
	if err != nil {
		return nil, err
	}
	newPlugin, ok := v.Interface().(func() sdk.Plugin)
	if !ok {
		return nil, fmt.Errorf("expected func New() sdk.Plugin")
	}
	p := newPlugin()
	if p == nil {
		return nil, fmt.Errorf("New() == nil")
	}
	return p, nil
}
