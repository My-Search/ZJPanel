package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

const usage = `zjpanel plugin create ID | validate DIR | test DIR | dev DIR | build DIR ZIP [KEY] | keygen KEY | catalog KEY INDEX ZIP... (INDEX 已存在时按插件 ID 增量合并)`

// RunCLI 在 boot.Run 之前调用。开发工具绝不连接真实面板数据库或读取面板凭据。
func RunCLI(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errors.New(usage)
	}
	name := args[1]
	switch args[0] {
	case "create":
		return scaffold(name)
	case "keygen":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err = writeNew(name, []byte(base64.StdEncoding.EncodeToString(priv))); err == nil {
			fmt.Printf("%s=%s\n", catalogKey, base64.StdEncoding.EncodeToString(pub))
		}
		return err
	case "catalog":
		if len(args) < 4 {
			return errors.New(usage)
		}
		key, err := signingKey(name)
		if err != nil {
			return err
		}
		var entries []CatalogEntry
		if raw, err := os.ReadFile(args[2]); err == nil {
			var env catalogEnvelope
			if err := json.Unmarshal(raw, &env); err != nil {
				return err
			}
			if err := checkSignature(key.Public().(ed25519.PublicKey), env.Payload, env.Signature); err != nil {
				return fmt.Errorf("existing catalog signature: %w", err)
			}
			if err := json.Unmarshal(env.Payload, &entries); err != nil {
				return err
			}
			if err := validateCatalogEntries(entries); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		seen := map[string]bool{}
		var updates []CatalogEntry
		for _, file := range args[3:] {
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			data, err := limited(f, maxGitHubZip)
			f.Close()
			if err != nil {
				return err
			}
			info, err := inspectForBuild(data, key)
			if err != nil {
				return err
			}
			if seen[info.ID] {
				return fmt.Errorf("duplicate: %s", info.ID)
			}
			seen[info.ID] = true
			sum := sha256.Sum256(data)
			updates = append(updates, CatalogEntry{ID: info.ID, Name: info.Name, Version: info.Version, Description: info.Description, File: filepath.Base(file), SHA256: hex.EncodeToString(sum[:]), Permissions: info.Permissions})
		}
		data, err := signedCatalog(mergeCatalog(entries, updates), key)
		if err != nil {
			return err
		}
		return writeReplace(args[2], data)
	case "build", "validate", "test", "dev":
		if args[0] == "dev" {
			return develop(ctx, name)
		}
		var key ed25519.PrivateKey
		if args[0] == "build" {
			if len(args) < 3 || len(args) > 4 {
				return errors.New(usage)
			}
			if len(args) == 4 {
				var err error
				key, err = signingKey(args[3])
				if err != nil {
					return err
				}
			}
		}
		data, err := buildArchive(name, key)
		if err != nil {
			return err
		}
		info, err := inspectForBuild(data, key)
		if err != nil {
			return err
		}
		if args[0] == "build" {
			if err = writeNew(args[2], data); err != nil {
				return err
			}
		}
		if args[0] == "test" || args[0] == "validate" {
			env, err := openDev(data)
			if err != nil {
				return err
			}
			defer env.close()
			if args[0] == "test" {
				if err = env.manager.Disable(env.id); err != nil {
					return err
				}
				if err = env.manager.Enable(env.id); err != nil {
					return err
				}
				if err = env.manager.Uninstall(env.id); err != nil {
					return err
				}
			}
		}
		fmt.Printf("%s@%s %s\n", info.ID, info.Version, info.Digest)
		return nil
	}
	return errors.New(usage)
}

func inspectForBuild(data []byte, key ed25519.PrivateKey) (Preview, error) {
	if key == nil {
		return Inspect(data)
	}
	return inspect(data, func(payload []byte, sig string) error {
		return checkSignature(key.Public().(ed25519.PublicKey), payload, sig)
	})
}

func writeNew(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// 目录索引允许原地升级：先完整写入同目录临时文件再原子替换，避免读者读到半个 JSON。
func writeReplace(name string, data []byte) error {
	tmp := name + ".tmp-" + pkg.RandomHex(6)
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}
func signingKey(file string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("Ed25519 key")
	}
	return ed25519.PrivateKey(key), nil
}

// 只打包源码、清单、前端构建产物；密钥、环境文件、测试文件、工程依赖均不应随包分发。
func buildArchive(dir string, key ed25519.PrivateKey) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var size int64
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name != "." && name != "dist" && !strings.HasPrefix(name, "dist/") || name != "." && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		asset := strings.HasPrefix(name, "dist/") && !strings.HasPrefix(d.Name(), ".")
		src := !strings.Contains(name, "/") && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
		if name != "plugin.yaml" && !asset && !src {
			return nil
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		data, err := limited(f, min(maxPluginFileBytes, maxPluginTotalSize-size))
		f.Close()
		if err != nil {
			return err
		}
		size += int64(len(data))
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	info, err := Inspect(buf.Bytes())
	if err != nil {
		return nil, err
	}
	if key == nil {
		return buf.Bytes(), nil
	}
	sig := ed25519.Sign(key, []byte(info.Digest))
	r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		return nil, err
	}
	var signed bytes.Buffer
	zw = zip.NewWriter(&signed)
	for _, entry := range r.File {
		if err = zw.Copy(entry); err != nil {
			return nil, err
		}
	}
	w, err := zw.Create("plugin.sig")
	if err != nil {
		return nil, err
	}
	if _, err = w.Write([]byte(base64.StdEncoding.EncodeToString(sig))); err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return signed.Bytes(), nil
}

func scaffold(id string) error {
	if !ValidID(id) || id == "core" || id == "builtin" {
		return fs.ErrInvalid
	}
	if err := os.Mkdir(id, 0755); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(id, "dist"), 0755); err != nil {
		return err
	}
	for name, content := range map[string]string{
		"plugin.yaml": `id: "ID_HERE"
name: "ID_HERE"
version: 1.0.0
apiVersion: 1
permissions: [ui, http.route]
menu:
  - title: "ID_HERE"
    path: /
`,
		"main.go": `package main

import (
    "net/http"
    sdk "zjpanel/backend/sdk/plugin"
)

type Plugin struct{}

func New() sdk.Plugin { return &Plugin{} }
func (p *Plugin) Meta() sdk.Meta { return sdk.Meta{ID: "ID_HERE", Name: "ID_HERE", Version: "1.0.0"} }
func (p *Plugin) OnInit(ctx sdk.Context) error {
    ctx.RegisterRoute("GET", "/hello", func(w http.ResponseWriter, r *http.Request) {
        w.Write([]byte("ID_HERE"))
    })
    return nil
}
func (p *Plugin) OnShutdown() {}
`,
		"dist/index.html": `<!doctype html><main class="zjp-card" id="app"></main>
<script>
const catalog = {'zh-CN':{hello:'你好'},'en-US':{hello:'Hello'}}
ZJP.ready.then(async () => {
  document.getElementById('app').textContent = ZJP.t(catalog, 'hello') + ' · ' + await ZJP.request('/hello')
})
</script>
`,
	} {
		if err := writeNew(filepath.Join(id, name), []byte(strings.ReplaceAll(content, "ID_HERE", id))); err != nil {
			return err
		}
	}
	return nil
}

type devEnv struct {
	id      string
	manager *Manager
	close   func()
}

func openDev(data []byte) (*devEnv, error) {
	dir, err := os.MkdirTemp("", "zjp-plugin-dev-")
	if err != nil {
		return nil, err
	}
	var cleanup []func()
	closeEnv := func() {
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
		_ = os.RemoveAll(dir)
	}
	ok := false
	defer func() {
		if !ok {
			closeEnv()
		}
	}()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	cleanup = append(cleanup, func() { sqlDB.Close() })
	if err = db.AutoMigrate(&model.PluginRecord{}, &model.PluginSetting{}, &model.PluginRevision{}, &model.PluginDiagnostic{}, &model.SshHost{}); err != nil {
		return nil, err
	}
	clock := cron.New()
	manager := New(&pkg.Config{DataDir: dir, AppDir: dir}, db, pkg.NewSecretBox([]byte(pkg.RandomHex(16))),
		bus.New(), mcp.NewRegistry(), certdns.NewDNSRegistry(), targets.NewTargetRegistry(),
		func(s string, f func()) any { id, _ := clock.AddFunc(s, f); return id },
		func(id any) { clock.Remove(id.(cron.EntryID)) })
	cleanup = append(cleanup, manager.StopAll)
	id, err := manager.InstallZip(data)
	if err != nil {
		return nil, err
	}
	info, err := Inspect(data)
	if err != nil {
		return nil, err
	}
	if err = manager.Approve(id, info.Digest); err != nil {
		return nil, err
	}
	if err = manager.Enable(id); err != nil {
		return nil, err
	}
	ok = true
	return &devEnv{id, manager, closeEnv}, nil
}

// dev 在本机独立临时面板中运行；每次刷新时检查包内容，失败的重载不覆盖上一个运行实例。
func develop(ctx context.Context, dir string) error {
	data, err := buildArchive(dir, nil)
	if err != nil {
		return err
	}
	env, err := openDev(data)
	if err != nil {
		return err
	}
	defer func() { env.close() }()
	addr := "127.0.0.1:9317"
	prefix := "/" + pkg.RandomHex(24) + "/"
	mux := http.NewServeMux()
	var lock = make(chan struct{}, 1)
	mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr {
			http.NotFound(w, r)
			return
		}
		lock <- struct{}{}
		defer func() { <-lock }()
		sub := strings.TrimPrefix(r.URL.Path, prefix)
		switch {
		case sub == "":
			next, e := buildArchive(dir, nil)
			if e == nil && (!bytes.Equal(data, next) || env.manager.current(env.id) == nil) {
				var newEnv *devEnv
				newEnv, e = openDev(next)
				if e == nil {
					env.close()
					env = newEnv
					data = next
				}
			}
			if e != nil {
				http.Error(w, e.Error(), 400)
				return
			}
			w.Header().Set("Content-Type", "text/html;charset=utf-8")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cache-Control", "no-store")
			instance := env.manager.current(env.id)
			if instance == nil {
				http.Error(w, "worker stopped", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(strings.ReplaceAll(devPage, "__INSTANCE__", instance.instance)))
		case strings.HasPrefix(sub, "page/"):
			env.manager.ServeAsset(w, r, env.id, strings.TrimPrefix(sub, "page"))
		case strings.HasPrefix(sub, "api/"):
			path := strings.TrimPrefix(sub, "api")
			r.URL.Path = "/api/plugin/" + env.id + path
			r.URL.RawPath = ""
			env.manager.DispatchRoute(w, r, env.id, path)
		default:
			http.NotFound(w, r)
		}
	})
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	fmt.Printf("http://%s%s\n", addr, prefix)
	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

const devPage = `<!doctype html><meta charset="utf-8"><iframe sandbox="allow-scripts" style="border:none;width:100%;height:96vh"></iframe>
<script>
const frame = document.querySelector('iframe'), channel = new MessageChannel()
const valid = p => typeof p === 'string' && /^\/[\w./~-]*(?:\?[^#]*)?$/.test(p) && !p.split('?')[0].split('/').includes('..')
const sub = new URLSearchParams(location.search).get('path') || '/'
if (!valid(sub)) throw Error('path')
channel.port1.onmessage = async ({data: {id,action,args}}) => {
  try {
    let value
    if (action === 'request' && valid(args.path) && ['GET','POST','PUT','PATCH','DELETE'].includes(args.method)) {
      const r = await fetch('api'+args.path, {
        method: args.method, headers: {'Content-Type':'application/json', 'X-ZJPanel-Plugin-Instance':'__INSTANCE__'},
        body: args.method === 'GET' ? undefined : JSON.stringify(args.body),
      })
      if (!r.ok) throw Error(r.status)
      value = r.headers.get('content-type')?.includes('application/json') ? await r.json() : await r.text()
    } else if(action==='message') alert(args)
    else if(action==='confirm') value = confirm(args)
    else if(action==='navigate' && valid(args)) location.search = new URLSearchParams({path:args})
    else throw Error(action)
    channel.port1.postMessage({id,value})
  } catch(e) { channel.port1.postMessage({id,error:String(e)}) }
}
frame.onload=()=>{
  frame.onload = null
  const locale = navigator.language.startsWith('zh') ? 'zh-CN' : 'en-US'
  const theme = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  frame.contentWindow.postMessage({type:'zjp.connect',locale,theme,path:sub},'*',[channel.port2])
}
frame.src='page'+sub.split('?')[0]+'?_instance=__INSTANCE__'
</script>`
