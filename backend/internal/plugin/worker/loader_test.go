package worker

import (
	"testing"
	sdk "zjpanel/backend/sdk/plugin"
)

func TestInterpreterPlugin(t *testing.T) {
	src, err := Source(map[string]string{"main.go": `package main
import sdk "zjpanel/backend/sdk/plugin"
type P struct{ ctx sdk.Context }
func New() sdk.Plugin{return &P{}}
func(p *P)Meta()sdk.Meta{return sdk.Meta{ID:"demo",Version:version}}
func(p *P)OnInit(c sdk.Context)error{p.ctx=c;return nil}
func(p *P)OnShutdown(){}
`, "version.go": `package main
const version="1.0.0"`})
	if err != nil {
		t.Fatal(err)
	}
	p, err := load(src)
	if err != nil {
		t.Fatal(err)
	}
	if meta := p.Meta(); meta.ID != "demo" || meta.Version != "1.0.0" {
		t.Fatal(meta)
	}
	var c sdk.Context = &child{}
	if err := p.OnInit(c); err != nil {
		t.Fatal(err)
	}
	p.OnShutdown()
}
func TestSourcePolicy(t *testing.T) {
	for _, s := range []string{`import "os"`, `import "net"`, `import "reflect"`, `func init(){}`, `func f(){go f()}`} {
		if _, err := Source(map[string]string{"main.go": "package main\n" + s}); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}
