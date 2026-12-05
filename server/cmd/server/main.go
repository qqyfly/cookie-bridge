package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/cli"
	"github.com/cookie-bridge/server/internal/config"
	"github.com/cookie-bridge/server/internal/handler"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/repository"
	"github.com/cookie-bridge/server/internal/service"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	args := os.Args[1:]
	if len(args) > 0 && args[0] == "token" {
		if err := cli.RunTokenCommand(ctx, args[1:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	serveArgs := args
	if len(args) > 0 && args[0] == "serve" {
		serveArgs = args[1:]
	} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		printRootUsage()
		os.Exit(1)
	}

	if err := runServe(ctx, serveArgs); err != nil {
		fmt.Fprintf(os.Stderr, "server exited with error: %v\n", err)
		os.Exit(1)
	}
}

func runServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to JSON config file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	logger := newLogger(cfg.LogLevel)

	poolCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	pool, err := pgxpool.New(poolCtx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return fmt.Errorf("create postgresql pool: %w", err)
	}
	defer pool.Close()

	pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := pool.Ping(pingCtx); err != nil {
		pingCancel()
		return fmt.Errorf("ping postgresql: %w", err)
	}
	pingCancel()

	tokenRepo := repository.NewTokenRepository(pool)
	syncRepo := repository.NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	readSvc := service.NewCookieReadService(syncRepo)

	rootHandler := buildHTTPHandler(pool, tokenRepo, syncSvc, readSvc, cfg, logger)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           rootHandler,
		ReadTimeout:       cfg.ReadTimeout,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("cookie-bridge server listening", "addr", cfg.ListenAddr)
		if listenErr := srv.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
			errCh <- listenErr
		}
		close(errCh)
	}()

	select {
	case listenErr := <-errCh:
		return listenErr
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining connections")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer shutdownCancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful server shutdown: %w", err)
		}
		logger.Info("server stopped cleanly")
		return nil
	}
}

func buildHTTPHandler(
	db handler.DBPinger,
	tokenStore auth.TokenStore,
	syncer handler.CookieSyncer,
	reader handler.CookieReader,
	cfg config.Config,
	logger *slog.Logger,
) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", handler.NewHealthHandler(db, logger))

	authMW := auth.Authenticate(tokenStore, logger)
	mux.Handle("GET /api/v1/auth/verify",
		authMW(handler.NewVerifyHandler()),
	)
	mux.Handle("POST /api/v1/sync/cookies",
		authMW(auth.RequireScope(model.ScopeCookiesWrite)(
			handler.NewSyncHandler(syncer, cfg.MaxBodyBytes, logger),
		)),
	)
	mux.Handle("GET /api/v1/cookies",
		authMW(auth.RequireScope(model.ScopeCookiesRead)(
			handler.NewGetCookiesHandler(reader, logger),
		)),
	)
	mux.Handle("GET /api/v1/cookies/sites",
		authMW(auth.RequireScope(model.ScopeCookiesRead)(
			handler.NewListSitesHandler(reader, logger),
		)),
	)

	return handler.RecoverPanic(logger)(
		handler.AccessLog(logger)(
			handler.CORS(cfg.CORSAllowedOrigins)(mux),
		),
	)
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}

func printRootUsage() {
	fmt.Fprintln(os.Stderr, "Usage:")
	fmt.Fprintln(os.Stderr, "  server [serve] [--config config.json]")
	fmt.Fprintln(os.Stderr, "  server token <create|list|revoke> [options]")
}
