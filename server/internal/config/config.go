package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultConfigPath is the default configuration file path used when --config is omitted.
const DefaultConfigPath = "config.json"

// DatabaseConfig holds structured PostgreSQL connection settings.
type DatabaseConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	DBName   string `json:"dbname"`
	SSLMode  string `json:"sslmode"`
}

// Config holds runtime settings loaded from the JSON configuration file.
type Config struct {
	DatabaseURL        string
	ListenAddr         string
	MaxBodyBytes       int64
	CORSAllowedOrigins string
	ReadTimeout        time.Duration
	WriteTimeout       time.Duration
	IdleTimeout        time.Duration
	ShutdownTimeout    time.Duration
	LogLevel           string
}

type fileConfig struct {
	DatabaseURL        string          `json:"database_url"`
	Database           *DatabaseConfig `json:"database"`
	ListenAddr         string          `json:"listen_addr"`
	MaxBodyBytes       int64           `json:"max_body_bytes"`
	CORSAllowedOrigins string          `json:"cors_allowed_origins"`
	ReadTimeout        string          `json:"read_timeout"`
	WriteTimeout       string          `json:"write_timeout"`
	IdleTimeout        string          `json:"idle_timeout"`
	ShutdownTimeout    string          `json:"shutdown_timeout"`
	LogLevel           string          `json:"log_level"`
}

// Load reads and validates configuration from a JSON file at path.
func Load(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config file %q: %w", path, err)
	}

	var fc fileConfig
	if err := json.Unmarshal(raw, &fc); err != nil {
		return Config{}, fmt.Errorf("parse config file %q: %w", path, err)
	}

	dbURL, err := resolveDatabaseURL(fc)
	if err != nil {
		return Config{}, err
	}

	readTimeout, err := parseDurationOrDefault("read_timeout", fc.ReadTimeout, 15*time.Second)
	if err != nil {
		return Config{}, err
	}
	writeTimeout, err := parseDurationOrDefault("write_timeout", fc.WriteTimeout, 15*time.Second)
	if err != nil {
		return Config{}, err
	}
	idleTimeout, err := parseDurationOrDefault("idle_timeout", fc.IdleTimeout, 60*time.Second)
	if err != nil {
		return Config{}, err
	}
	shutdownTimeout, err := parseDurationOrDefault("shutdown_timeout", fc.ShutdownTimeout, 10*time.Second)
	if err != nil {
		return Config{}, err
	}

	listenAddr := strings.TrimSpace(fc.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8080"
	}

	maxBodyBytes := fc.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = 2 << 20 // 2 MiB
	}

	corsOrigins := strings.TrimSpace(fc.CORSAllowedOrigins)
	if corsOrigins == "" {
		corsOrigins = "*"
	}

	logLevel := strings.ToLower(strings.TrimSpace(fc.LogLevel))
	if logLevel == "" {
		logLevel = "info"
	}

	return Config{
		DatabaseURL:        dbURL,
		ListenAddr:         listenAddr,
		MaxBodyBytes:       maxBodyBytes,
		CORSAllowedOrigins: corsOrigins,
		ReadTimeout:        readTimeout,
		WriteTimeout:       writeTimeout,
		IdleTimeout:        idleTimeout,
		ShutdownTimeout:    shutdownTimeout,
		LogLevel:           logLevel,
	}, nil
}

func resolveDatabaseURL(fc fileConfig) (string, error) {
	if direct := strings.TrimSpace(fc.DatabaseURL); direct != "" {
		return direct, nil
	}
	if fc.Database == nil {
		return "", fmt.Errorf("config must specify either database_url or database settings")
	}

	host := strings.TrimSpace(fc.Database.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := fc.Database.Port
	if port <= 0 {
		port = 5432
	}
	user := strings.TrimSpace(fc.Database.User)
	if user == "" {
		return "", fmt.Errorf("database.user is required")
	}
	dbname := strings.TrimSpace(fc.Database.DBName)
	if dbname == "" {
		return "", fmt.Errorf("database.dbname is required")
	}
	sslmode := strings.TrimSpace(fc.Database.SSLMode)
	if sslmode == "" {
		sslmode = "disable"
	}

	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(user, fc.Database.Password),
		Host:   host + ":" + strconv.Itoa(port),
		Path:   "/" + dbname,
	}
	q := u.Query()
	q.Set("sslmode", sslmode)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func parseDurationOrDefault(field, raw string, fallback time.Duration) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid %s %q: must be a positive Go duration (e.g. \"15s\")", field, raw)
	}
	return d, nil
}
