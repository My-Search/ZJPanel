//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 仅操作同一临时文件系统内的示例文件，不需要 root、真实站点或系统账号。
func TestDefenseReversibleActions(t *testing.T) {
	root := t.TempDir()
	old := stateDir
	stateDir = filepath.Join(root, "state")
	t.Cleanup(func() { stateDir = old })
	p := defaultDefensePolicy()
	p.WebRoots = []string{root}
	freshPolicy(t, p)
	keys := filepath.Join(root, ".ssh", "authorized_keys")
	if err := os.Mkdir(filepath.Dir(keys), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keys, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keys, 0666); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"action": "permissions", "source": keys, "value": "0666"}
	if ok, _ := defenseActionCmd(req); ok {
		t.Fatal("unconfirmed change accepted")
	}
	req["confirm"] = true
	ok, id := defenseActionCmd(req)
	if !ok {
		t.Fatal(id)
	}
	mode := func(want os.FileMode) {
		t.Helper()
		st, err := os.Stat(keys)
		if err != nil || st.Mode().Perm() != want {
			t.Fatalf("expected mode %o", want)
		}
	}
	mode(0600)
	restore := func(id string) (bool, string) {
		return defenseActionCmd(map[string]any{"action": "restore", "confirm": true, "id": id})
	}
	if ok, msg := restore(id); !ok {
		t.Fatal(msg)
	}
	mode(0666)
	if ok, _ := restore(id); ok {
		t.Fatal("replayed restore")
	}
	script := filepath.Join(root, "sample.aspx")
	data := []byte("ProcessStartInfo")
	if err := os.WriteFile(script, data, 0600); err != nil {
		t.Fatal(err)
	}
	req = map[string]any{"action": "quarantine", "source": script, "digest": "old", "confirm": true}
	if ok, _ := defenseActionCmd(req); ok {
		t.Fatal("stale digest accepted")
	}
	req["digest"] = contentDigest(data)
	ok, id = defenseActionCmd(req)
	if !ok {
		t.Fatal(id)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatal("file remained in site")
	}
	ok, list := defenseActionCmd(map[string]any{"action": "list"})
	if !ok {
		t.Fatal("cannot read recovery list")
	}
	var entries []map[string]any
	if json.Unmarshal([]byte(list), &entries) != nil || len(entries) != 1 || entries[0]["id"] != id {
		t.Fatal("missing recovery record")
	}
	if err := os.WriteFile(script, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if ok, _ := restore(id); ok {
		t.Fatal("restore overwrote new file")
	}
	if b, err := os.ReadFile(script); err != nil || string(b) != "replacement" {
		t.Fatal("replacement damaged")
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if ok, msg := restore(id); !ok {
		t.Fatal(msg)
	}
	if b, err := os.ReadFile(script); err != nil || contentDigest(b) != contentDigest(data) {
		t.Fatal("original bytes not restored")
	}
	link := filepath.Join(root, "link.aspx")
	if err := os.Symlink(script, link); err != nil {
		t.Fatal(err)
	}
	req["source"] = link
	if ok, _ := defenseActionCmd(req); ok {
		t.Fatal("symbolic link accepted")
	}
}
