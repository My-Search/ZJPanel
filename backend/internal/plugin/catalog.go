package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/semver"
	"zjpanel/backend/internal/extmcp"
)

const catalogURL = "ZJPANEL_PLUGIN_CATALOG_URL"
const catalogKey = "ZJPANEL_PLUGIN_CATALOG_KEY"

// 市场签名覆盖原始目录字节，目录内的 sha256 再绑定 zip。包签名独立覆盖解包后的内容摘要。
type catalogEnvelope struct {
	Payload   []byte `json:"payload"`
	Signature string `json:"signature"`
}
type CatalogEntry struct {
	Current     bool     `json:"current,omitempty"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	File        string   `json:"file"`
	SHA256      string   `json:"sha256"`
	Permissions []string `json:"permissions"`
}

func verifySignature(payload []byte, signature string) error {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv(catalogKey)))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New(catalogKey)
	}
	return checkSignature(key, payload, signature)
}
func checkSignature(key ed25519.PublicKey, payload []byte, signature string) error {
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(key), payload, sig) {
		return errors.New("invalid Ed25519 signature")
	}
	return nil
}
func signedCatalog(entries []CatalogEntry, key ed25519.PrivateKey) ([]byte, error) {
	payload, err := json.Marshal(entries)
	if err != nil {
		return nil, err
	}
	return json.Marshal(catalogEnvelope{Payload: payload, Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload))})
}
func parseCatalog(data []byte) ([]CatalogEntry, error) {
	var env catalogEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	if err := verifySignature(env.Payload, env.Signature); err != nil {
		return nil, err
	}
	var entries []CatalogEntry
	if err := json.Unmarshal(env.Payload, &entries); err != nil {
		return nil, err
	}
	if err := validateCatalogEntries(entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func validateCatalogEntries(entries []CatalogEntry) error {
	seen := map[string]bool{}
	for _, e := range entries {
		if !ValidID(e.ID) || seen[e.ID] || !strings.HasSuffix(e.File, ".zip") || path.Base(e.File) != e.File || strings.ContainsAny(e.File, "\\:?#%") || len(e.SHA256) != 64 || !semver.IsValid(version(e.Version)) {
			return fmt.Errorf("catalog entry: %s", e.ID)
		}
		seen[e.ID] = true
	}
	return nil
}

// mergeCatalog 按插件 ID 增量替换或追加条目，保留目录里其它已发布的插件，实现单独发版。
func mergeCatalog(existing, updates []CatalogEntry) []CatalogEntry {
	byID := map[string]CatalogEntry{}
	for _, e := range existing {
		byID[e.ID] = e
	}
	for _, e := range updates {
		byID[e.ID] = e
	}
	out := make([]CatalogEntry, 0, len(byID))
	for _, e := range byID {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func CatalogConfigured() bool { return os.Getenv(catalogURL) != "" && os.Getenv(catalogKey) != "" }
func download(ctx context.Context, file string, limit int64) ([]byte, error) {
	location := os.Getenv(catalogURL)
	// 离线或内网部署可只读挂载已签名的静态目录，信任根仍来自管理员配置。
	if filepath.IsAbs(location) {
		if file == "" {
			file = filepath.Base(location)
		}
		f, err := os.OpenInRoot(filepath.Dir(location), file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return limited(f, limit)
	}
	base, err := url.Parse(location)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil {
		return nil, errors.New(catalogURL)
	}
	if file != "" {
		base = base.ResolveReference(&url.URL{Path: file})
	}
	r, err := http.NewRequestWithContext(ctx, "GET", base.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err := extmcp.PublicHTTPSClient().Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return limited(res.Body, limit)
}
func Catalog(ctx context.Context) ([]CatalogEntry, error) {
	if !CatalogConfigured() {
		return nil, errors.New(catalogURL + " / " + catalogKey)
	}
	data, err := download(ctx, "", 1<<20)
	if err != nil {
		return nil, err
	}
	return parseCatalog(data)
}
func DownloadCatalog(ctx context.Context, id, hash string) ([]byte, error) {
	items, err := Catalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.ID != id || item.SHA256 != hash {
			continue
		}
		data, err := download(ctx, item.File, maxGitHubZip)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != hash {
			return nil, errors.New("catalog SHA-256 mismatch")
		}
		info, err := Inspect(data)
		if err != nil {
			return nil, err
		}
		if info.ID != id || info.Version != item.Version {
			return nil, errors.New("catalog id/version mismatch")
		}
		return data, nil
	}
	return nil, errors.New("catalog entry changed")
}

// 同一 ID 仅展示严格较新的版本，不能用目录降级或替换内置插件。
func (m *Manager) CheckUpdates(entries []CatalogEntry) {
	installed := map[string]PluginInfo{}
	for _, p := range m.List() {
		installed[p.ID] = p
	}
	for i, e := range entries {
		if p, ok := installed[e.ID]; ok {
			entries[i].Current = p.Builtin || semver.Compare(version(e.Version), version(p.Version)) <= 0
		}
	}
}
