package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadFromStructuredDatabase(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	content := `{
		"database": {
			"host": "127.0.0.1",
			"port": 5432,
			"user": "cookie_bridge",
			"password": "p@ss:word/123",
			"dbname": "cookie_bridge",
			"sslmode": "disable"
		},
		"listen_addr": "127.0.0.1:9090",
		"read_timeout": "20s"
	}`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	wantURL := "postgres://cookie_bridge:p%40ss%3Aword%2F123@127.0.0.1:5432/cookie_bridge?sslmode=disable"
	if cfg.DatabaseURL != wantURL {
		t.Fatalf("DatabaseURL = %q, want %q", cfg.DatabaseURL, wantURL)
	}
	if cfg.ListenAddr != "127.0.0.1:9090" {
		t.Fatalf("ListenAddr = %q, want 127.0.0.1:9090", cfg.ListenAddr)
	}
	if cfg.ReadTimeout != 20*time.Second {
		t.Fatalf("ReadTimeout = %v, want 20s", cfg.ReadTimeout)
	}
	if cfg.MaxBodyBytes != 2<<20 {
		t.Fatalf("MaxBodyBytes = %d, want %d", cfg.MaxBodyBytes, 2<<20)
	}
}

func TestLoadInvalidDuration(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "bad.json")
	content := `{
		"database_url": "postgres://u:p@127.0.0.1:5432/db?sslmode=disable",
		"write_timeout": "not-a-duration"
	}`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(cfgPath); err == nil {
		t.Fatal("expected error for invalid write_timeout, got nil")
	}
}
