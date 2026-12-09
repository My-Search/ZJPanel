package inheritedmcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"zjpanel/backend/internal/extmcp"
)

// snapshotVersion 快照格式版本；结构变化时递增，旧文件自动忽略。
const snapshotVersion = 1

// snapshot 工具清单快照（派生数据，可随时丢弃重建）。
// Fingerprint 是 Server 配置的哈希，配置变更后旧快照自动失效；不保存任何明文凭据。
type snapshot struct {
	Version     int               `json:"version"`
	Fingerprint string            `json:"fingerprint"`
	SyncedAt    time.Time         `json:"syncedAt"`
	Protocol    string            `json:"protocol"`
	Tools       []extmcp.ToolSpec `json:"tools"`
}

func (r *Runtime) snapshotPath(id string) string {
	return filepath.Join(r.dir, id+".json")
}

func (r *Runtime) loadSnapshot(s *server) (snapshot, bool) {
	b, err := os.ReadFile(r.snapshotPath(s.def.ID))
	if err != nil {
		return snapshot{}, false
	}
	var snap snapshot
	if err := json.Unmarshal(b, &snap); err != nil || snap.Version != snapshotVersion {
		return snapshot{}, false
	}
	if snap.Fingerprint != fingerprint(s.srv) {
		return snapshot{}, false
	}
	if len(snap.Tools) > s.def.MaxTools {
		return snapshot{}, false
	}
	return snap, true
}

func (r *Runtime) saveSnapshot(s *server, specs []extmcp.ToolSpec, proto string, at time.Time) error {
	snap := snapshot{
		Version:     snapshotVersion,
		Fingerprint: fingerprint(s.srv),
		SyncedAt:    at,
		Protocol:    proto,
		Tools:       specs,
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	path := r.snapshotPath(s.def.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// fingerprint 对影响工具清单的端点/鉴权方式/附加头做哈希，用于配置变更后让旧快照失效。
// 刻意不纳入 Token 与 SecretHeaders 的值：快照落盘只留摘要，不应携带任何凭据派生数据；
// Token 轮换后先注册旧工具、随即异步刷新即可，不构成一致性风险。
func fingerprint(srv extmcp.Server) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			_, _ = io.WriteString(h, p)
			_, _ = io.WriteString(h, "\n")
		}
	}
	write(srv.Transport, srv.URL, srv.AuthMode, srv.AuthHeader)
	for _, k := range sortedKeys(srv.Headers) {
		write("h:"+k, srv.Headers[k])
	}
	for _, k := range sortedKeys(srv.SecretHeaders) {
		write("s:" + k)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
