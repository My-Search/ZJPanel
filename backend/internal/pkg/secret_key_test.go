package pkg

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSecretKeyContinuity(t *testing.T) {
	t.Setenv("ZJPANEL_SECRET_KEY", "")
	dir := t.TempDir()
	first, err := EnsureSecretKey(dir)
	if err != nil || len(first) != 32 {
		t.Fatalf("first start: %v", err)
	}
	path := filepath.Join(dir, "secret.key")
	st, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0) {
		t.Fatal("expected private key file")
	}
	if err := os.WriteFile(filepath.Join(dir, "zjpanel.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := EnsureSecretKey(dir)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("restart did not preserve the original key")
	}
	t.Setenv("ZJPANEL_SECRET_KEY", "invalid")
	if _, err := EnsureSecretKey(dir); err == nil {
		t.Fatal("invalid environment setting must not fall back to disk")
	}
	t.Setenv("ZJPANEL_SECRET_KEY", hex.EncodeToString(first))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fromEnv, err := EnsureSecretKey(dir)
	if err != nil || !bytes.Equal(first, fromEnv) {
		t.Fatal("existing database with an injected key should still work")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("injected key persisted to disk")
	}
}

func TestSecretKeyNeverOverwritesInvalidFile(t *testing.T) {
	t.Setenv("ZJPANEL_SECRET_KEY", "")
	for _, content := range []string{"", "  \n", "invalid"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "secret.key")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureSecretKey(dir); err == nil {
			t.Fatal("accepted an invalid key")
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != content {
			t.Fatal("modified original key file")
		}
	}
}

func TestSecretKeyMissingOnExistingInstallation(t *testing.T) {
	t.Setenv("ZJPANEL_SECRET_KEY", "")
	for _, name := range []string{"zjpanel.db", "zjpanel.db-wal", "zjpanel.db-shm", "zjpanel.db-journal", "restore-pending.json"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := EnsureSecretKey(dir); err == nil {
				t.Fatal("generated a replacement key")
			}
			if _, err := os.Stat(filepath.Join(dir, "secret.key")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected key file")
			}
		})
	}
}
