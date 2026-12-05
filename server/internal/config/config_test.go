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
		"read_timeout": "20s",
		"write_timeout": "25s",
		"idle_timeout": "90s",
		"shutdown_timeout": "12s",
		"cors_allowed_origins": "chrome-extension://abc",
		"log_level": "DEBUG"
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
	if cfg.ReadTimeout != 20*time.Second || cfg.WriteTimeout != 25*time.Second ||
		cfg.IdleTimeout != 90*time.Second || cfg.ShutdownTimeout != 12*time.Second {
		t.Fatalf("unexpected timeouts: %+v", cfg)
	}
	if cfg.MaxBodyBytes != 2<<20 {
		t.Fatalf("MaxBodyBytes = %d, want %d", cfg.MaxBodyBytes, 2<<20)
	}
	if cfg.CORSAllowedOrigins != "chrome-extension://abc" {
		t.Fatalf("CORSAllowedOrigins = %q", cfg.CORSAllowedOrigins)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("LogLevel = %q, want debug", cfg.LogLevel)
	}
}

func TestLoadFromDirectDatabaseURLAndDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	content := `{
		"database_url": "postgres://user:pass@localhost:5432/db?sslmode=disable"
	}`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:8080" {
		t.Fatalf("default ListenAddr = %q, want 127.0.0.1:8080", cfg.ListenAddr)
	}
	if cfg.CORSAllowedOrigins != "*" {
		t.Fatalf("default CORSAllowedOrigins = %q, want *", cfg.CORSAllowedOrigins)
	}
	if cfg.LogLevel != "info" {
		t.Fatalf("default LogLevel = %q, want info", cfg.LogLevel)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing file", func(t *testing.T) {
		if _, err := Load(filepath.Join(dir, "nonexistent.json")); err == nil {
			t.Fatal("expected error for nonexistent file")
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		p := filepath.Join(dir, "bad_json.json")
		_ = os.WriteFile(p, []byte(`{bad`), 0o600)
		if _, err := Load(p); err == nil {
			t.Fatal("expected error for malformed json")
		}
	})

	t.Run("missing database settings", func(t *testing.T) {
		p := filepath.Join(dir, "no_db.json")
		_ = os.WriteFile(p, []byte(`{"listen_addr":":8080"}`), 0o600)
		if _, err := Load(p); err == nil {
			t.Fatal("expected error when both database_url and database are missing")
		}
	})

	t.Run("missing database user", func(t *testing.T) {
		p := filepath.Join(dir, "no_user.json")
		_ = os.WriteFile(p, []byte(`{"database":{"dbname":"cb"}}`), 0o600)
		if _, err := Load(p); err == nil {
			t.Fatal("expected error when database.user is empty")
		}
	})

	t.Run("missing database dbname", func(t *testing.T) {
		p := filepath.Join(dir, "no_dbname.json")
		_ = os.WriteFile(p, []byte(`{"database":{"user":"cb"}}`), 0o600)
		if _, err := Load(p); err == nil {
			t.Fatal("expected error when database.dbname is empty")
		}
	})

	t.Run("invalid duration", func(t *testing.T) {
		p := filepath.Join(dir, "bad_dur.json")
		_ = os.WriteFile(p, []byte(`{"database_url":"postgres://u:p@127.0.0.1:5432/db","write_timeout":"-5s"}`), 0o600)
		if _, err := Load(p); err == nil {
			t.Fatal("expected error for non-positive write_timeout")
		}
	})
}
