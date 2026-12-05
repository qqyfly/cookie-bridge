package cli

import (
	"bytes"
	"context"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/config"
)

func TestRunTokenCommandUsageAndValidation(t *testing.T) {
	ctx := context.Background()

	t.Run("missing subcommand", func(t *testing.T) {
		var out bytes.Buffer
		err := RunTokenCommand(ctx, nil, &out)
		if err == nil || !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("expected usage and error, got err=%v out=%q", err, out.String())
		}
	})

	t.Run("help", func(t *testing.T) {
		var out bytes.Buffer
		if err := RunTokenCommand(ctx, []string{"--help"}, &out); err != nil {
			t.Fatalf("unexpected error for --help: %v", err)
		}
		if !strings.Contains(out.String(), "token create") {
			t.Fatalf("expected usage text, got %q", out.String())
		}
	})

	t.Run("unknown subcommand", func(t *testing.T) {
		var out bytes.Buffer
		err := RunTokenCommand(ctx, []string{"unknown"}, &out)
		if err == nil {
			t.Fatal("expected error for unknown subcommand")
		}
	})

	t.Run("create validation", func(t *testing.T) {
		cases := [][]string{
			{"create", "--name", "mac"},
			{"create", "--user", "pierre"},
			{"create", "--user", "pierre", "--name", "mac", "--scopes", "admin:all"},
			{"create", "--user", "pierre", "--name", "mac", "--sites", "https://bad.com"},
			{"create", "--user", "pierre", "--name", "mac", "--expires-in", "-10m"},
		}
		for _, args := range cases {
			var out bytes.Buffer
			if err := RunTokenCommand(ctx, args, &out); err == nil {
				t.Errorf("RunTokenCommand(%v) expected error, got nil", args)
			}
		}
	})

	t.Run("revoke validation", func(t *testing.T) {
		var out bytes.Buffer
		if err := RunTokenCommand(ctx, []string{"revoke", "--id", "not-a-uuid"}, &out); err == nil {
			t.Fatal("expected error for invalid --id UUID")
		}
	})
}

func TestParseScopesAndSites(t *testing.T) {
	scopes, err := parseScopes("cookies:write, cookies:read, cookies:write")
	if err != nil {
		t.Fatalf("parseScopes error: %v", err)
	}
	wantScopes := []string{"cookies:write", "cookies:read"}
	if !reflect.DeepEqual(scopes, wantScopes) {
		t.Fatalf("scopes = %v, want %v", scopes, wantScopes)
	}

	if _, err := parseScopes(" , "); err == nil {
		t.Fatal("expected error for empty scopes")
	}

	sites, err := parseSites("Example.COM, .sub.Test.org., example.com")
	if err != nil {
		t.Fatalf("parseSites error: %v", err)
	}
	wantSites := []string{"example.com", "sub.test.org"}
	if !reflect.DeepEqual(sites, wantSites) {
		t.Fatalf("sites = %v, want %v", sites, wantSites)
	}

	emptySites, err := parseSites("   ")
	if err != nil || emptySites != nil {
		t.Fatalf("expected nil sites for blank input, got %v, err=%v", emptySites, err)
	}
}

func TestRunTokenCommandIntegration(t *testing.T) {
	cfgPath := "../../config.json"
	if _, err := os.Stat(cfgPath); err != nil {
		t.Skip("skipping CLI integration test: server/config.json not present")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Skipf("skipping CLI integration test: %v", err)
	}

	ctx := context.Background()
	poolCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(poolCtx, cfg.DatabaseURL)
	if err != nil {
		t.Skipf("skipping CLI integration test: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(poolCtx); err != nil {
		t.Skipf("skipping CLI integration test: ping failed: %v", err)
	}

	testUser := "test-cli-" + uuid.NewString()
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM api_tokens WHERE user_id = $1`, testUser)
	})

	// 1. token create
	var createOut bytes.Buffer
	err = RunTokenCommand(ctx, []string{
		"create",
		"--config", cfgPath,
		"--user", testUser,
		"--name", "cli-test-chrome",
		"--scopes", "cookies:write",
		"--sites", "example.com",
		"--expires-in", "24h",
	}, &createOut)
	if err != nil {
		t.Fatalf("token create failed: %v\noutput:\n%s", err, createOut.String())
	}

	idMatch := regexp.MustCompile(`Token ID:\s+([0-9a-f-]+)`).FindStringSubmatch(createOut.String())
	if len(idMatch) != 2 {
		t.Fatalf("could not parse Token ID from output:\n%s", createOut.String())
	}
	tokenID := idMatch[1]
	if !strings.Contains(createOut.String(), "cb_live_") {
		t.Fatalf("expected raw cb_live_ token in output:\n%s", createOut.String())
	}

	// 2. token list
	var listOut bytes.Buffer
	if err := RunTokenCommand(ctx, []string{"list", "--config", cfgPath, "--user", testUser}, &listOut); err != nil {
		t.Fatalf("token list failed: %v", err)
	}
	if !strings.Contains(listOut.String(), tokenID) || !strings.Contains(listOut.String(), "active") {
		t.Fatalf("expected created active token in list output:\n%s", listOut.String())
	}

	// 3. token revoke
	var revokeOut bytes.Buffer
	if err := RunTokenCommand(ctx, []string{"revoke", "--config", cfgPath, "--id", tokenID}, &revokeOut); err != nil {
		t.Fatalf("token revoke failed: %v", err)
	}
	if !strings.Contains(revokeOut.String(), "has been revoked") {
		t.Fatalf("unexpected revoke output:\n%s", revokeOut.String())
	}

	// 4. token list --include-revoked shows revoked status
	var listRevokedOut bytes.Buffer
	if err := RunTokenCommand(ctx, []string{"list", "--config", cfgPath, "--user", testUser, "--include-revoked"}, &listRevokedOut); err != nil {
		t.Fatalf("token list --include-revoked failed: %v", err)
	}
	if !strings.Contains(listRevokedOut.String(), "revoked") {
		t.Fatalf("expected revoked status in list output:\n%s", listRevokedOut.String())
	}
}
