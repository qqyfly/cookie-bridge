package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/config"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/repository"
	"github.com/cookie-bridge/server/internal/service"
)

// RunTokenCommand dispatches `token create | list | revoke`.
func RunTokenCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		printTokenUsage(out)
		return fmt.Errorf("missing token subcommand")
	}

	subcmd := args[0]
	subArgs := args[1:]

	switch subcmd {
	case "create":
		return runTokenCreate(ctx, subArgs, out)
	case "list":
		return runTokenList(ctx, subArgs, out)
	case "revoke":
		return runTokenRevoke(ctx, subArgs, out)
	case "-h", "--help", "help":
		printTokenUsage(out)
		return nil
	default:
		printTokenUsage(out)
		return fmt.Errorf("unknown token subcommand %q", subcmd)
	}
}

func runTokenCreate(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	fs.SetOutput(out)

	configPath := fs.String("config", config.DefaultConfigPath, "Path to JSON config file")
	userID := fs.String("user", "", "Owner user_id (required)")
	name := fs.String("name", "", "Human-readable token label, e.g. macbook-chrome (required)")
	scopesRaw := fs.String("scopes", model.ScopeCookiesWrite, "Comma-separated scopes (cookies:write,cookies:read)")
	sitesRaw := fs.String("sites", "", "Optional comma-separated allowed site domains")
	expiresIn := fs.String("expires-in", "", "Optional expiration duration (e.g. 720h)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	uid := strings.TrimSpace(*userID)
	label := strings.TrimSpace(*name)
	if uid == "" {
		return fmt.Errorf("--user is required")
	}
	if label == "" {
		return fmt.Errorf("--name is required")
	}

	scopes, err := parseScopes(*scopesRaw)
	if err != nil {
		return err
	}

	allowedSites, err := parseSites(*sitesRaw)
	if err != nil {
		return err
	}

	var expiresAt *time.Time
	if rawExp := strings.TrimSpace(*expiresIn); rawExp != "" {
		d, err := time.ParseDuration(rawExp)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid --expires-in %q: must be a positive duration", rawExp)
		}
		t := time.Now().UTC().Add(d)
		expiresAt = &t
	}

	pool, err := openPoolFromConfig(ctx, *configPath)
	if err != nil {
		return err
	}
	defer pool.Close()

	rawToken, prefix, hash, err := auth.GenerateToken()
	if err != nil {
		return err
	}

	repo := repository.NewTokenRepository(pool)
	rec, err := repo.CreateToken(ctx, repository.CreateTokenParams{
		UserID:       uid,
		Name:         label,
		TokenPrefix:  prefix,
		TokenHash:    hash,
		Scopes:       scopes,
		AllowedSites: allowedSites,
		ExpiresAt:    expiresAt,
	})
	if err != nil {
		return err
	}

	fmt.Fprintln(out, "API token created successfully.")
	fmt.Fprintf(out, "  Token ID:      %s\n", rec.ID)
	fmt.Fprintf(out, "  User ID:       %s\n", rec.UserID)
	fmt.Fprintf(out, "  Name:          %s\n", rec.Name)
	fmt.Fprintf(out, "  Scopes:        %s\n", strings.Join(rec.Scopes, ", "))
	if len(rec.AllowedSites) > 0 {
		fmt.Fprintf(out, "  Allowed Sites: %s\n", strings.Join(rec.AllowedSites, ", "))
	} else {
		fmt.Fprintf(out, "  Allowed Sites: *\n")
	}
	if rec.ExpiresAt != nil {
		fmt.Fprintf(out, "  Expires At:    %s\n", rec.ExpiresAt.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(out, "  Expires At:    never\n")
	}
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "Raw Bearer Token (copy now; it will NOT be shown again):")
	fmt.Fprintf(out, "  %s\n", rawToken)
	return nil
}

func runTokenList(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("token list", flag.ContinueOnError)
	fs.SetOutput(out)

	configPath := fs.String("config", config.DefaultConfigPath, "Path to JSON config file")
	userID := fs.String("user", "", "Optional user_id filter")
	includeRevoked := fs.Bool("include-revoked", false, "Include revoked tokens")

	if err := fs.Parse(args); err != nil {
		return err
	}

	pool, err := openPoolFromConfig(ctx, *configPath)
	if err != nil {
		return err
	}
	defer pool.Close()

	repo := repository.NewTokenRepository(pool)
	tokens, err := repo.ListTokens(ctx, strings.TrimSpace(*userID), *includeRevoked)
	if err != nil {
		return err
	}

	if len(tokens) == 0 {
		fmt.Fprintln(out, "No matching tokens found.")
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tUSER\tNAME\tPREFIX\tSCOPES\tSTATUS\tLAST_USED\tCREATED")
	for _, t := range tokens {
		status := "active"
		if t.RevokedAt != nil {
			status = "revoked"
		} else if t.ExpiresAt != nil && !t.ExpiresAt.After(time.Now()) {
			status = "expired"
		}
		lastUsed := "-"
		if t.LastUsedAt != nil {
			lastUsed = t.LastUsedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s...\t%s\t%s\t%s\t%s\n",
			t.ID,
			t.UserID,
			t.Name,
			t.TokenPrefix,
			strings.Join(t.Scopes, ","),
			status,
			lastUsed,
			t.CreatedAt.UTC().Format(time.RFC3339),
		)
	}
	return tw.Flush()
}

func runTokenRevoke(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
	fs.SetOutput(out)

	configPath := fs.String("config", config.DefaultConfigPath, "Path to JSON config file")
	tokenID := fs.String("id", "", "Token UUID to revoke (required)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	parsedID, err := uuid.Parse(strings.TrimSpace(*tokenID))
	if err != nil {
		return fmt.Errorf("--id must be a valid token UUID")
	}

	pool, err := openPoolFromConfig(ctx, *configPath)
	if err != nil {
		return err
	}
	defer pool.Close()

	repo := repository.NewTokenRepository(pool)
	revoked, err := repo.RevokeToken(ctx, parsedID.String())
	if err != nil {
		return err
	}
	if !revoked {
		fmt.Fprintf(out, "Token %s was not found or is already revoked.\n", parsedID.String())
		return nil
	}
	fmt.Fprintf(out, "Token %s has been revoked.\n", parsedID.String())
	return nil
}

func openPoolFromConfig(ctx context.Context, configPath string) (*pgxpool.Pool, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}

	connCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(connCtx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect postgresql: %w", err)
	}
	if err := pool.Ping(connCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgresql: %w", err)
	}
	return pool, nil
}

func parseScopes(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		if s != model.ScopeCookiesWrite && s != model.ScopeCookiesRead {
			return nil, fmt.Errorf("unsupported scope %q (allowed: %s, %s)", s, model.ScopeCookiesWrite, model.ScopeCookiesRead)
		}
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--scopes must specify at least one valid scope")
	}
	return out, nil
}

func parseSites(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			continue
		}
		site, err := service.NormalizeSiteDomain(p)
		if err != nil {
			return nil, fmt.Errorf("invalid --sites entry %q: %w", p, err)
		}
		if _, dup := seen[site]; !dup {
			seen[site] = struct{}{}
			out = append(out, site)
		}
	}
	return out, nil
}

func printTokenUsage(out io.Writer) {
	fmt.Fprintln(out, "Usage:")
	fmt.Fprintln(out, "  server token create --user <user_id> --name <label> [--scopes cookies:write] [--sites a.com,b.com] [--expires-in 720h] [--config config.json]")
	fmt.Fprintln(out, "  server token list   [--user <user_id>] [--include-revoked] [--config config.json]")
	fmt.Fprintln(out, "  server token revoke --id <token_uuid> [--config config.json]")
}
