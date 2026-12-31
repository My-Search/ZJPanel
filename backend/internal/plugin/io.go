package plugin

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/pkg"
)

const maxIO = 2 << 20

func (c *ctxImpl) privateRoot(name string) (*os.Root, error) {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || name == "." {
		return nil, fs.ErrInvalid
	}
	dir := filepath.Join(c.DataDir(), "private")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}
func (c *ctxImpl) ReadFile(name string) ([]byte, error) {
	root, err := c.privateRoot(name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return limited(f, maxIO)
}
func (c *ctxImpl) WriteFile(name string, b []byte) error {
	if len(b) > maxIO {
		return fs.ErrInvalid
	}
	root, err := c.privateRoot(name)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	tmp := ".tmp-" + pkg.RandomHex(12)
	defer root.Remove(tmp)
	if err = root.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
func (c *ctxImpl) Fetch(method, url string, h map[string]string, b []byte) (int, []byte, error) {
	r, err := http.NewRequestWithContext(c.rt.lifetime, method, url, bytes.NewReader(b))
	if err != nil || r.URL.Scheme != "https" || r.URL.User != nil || len(b) > maxIO {
		return 0, nil, fs.ErrInvalid
	}
	if err = c.rt.scope.checkURL(r.URL); err != nil {
		return 0, nil, err
	}
	for k, v := range h {
		r.Header.Set(k, v)
	}
	resp, err := extmcp.PublicHTTPSClient().Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := limited(resp.Body, maxIO)
	return resp.StatusCode, data, err
}
func limited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err == nil && int64(len(b)) > max {
		return nil, fmt.Errorf("> %d bytes", max)
	}
	return b, err
}
