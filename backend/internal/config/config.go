package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// Config holds typed runtime configuration loaded from environment variables.
type Config struct {
	Port                  int
	DatabaseURL           string
	RedisURL              string
	AllowedOrigins        []string
	TrustProxy            bool
	LogLevel              slog.Level
	RateLimitSessionPerMin int
}

// Load reads configuration from environment variables with local-dev defaults.
// It fails fast if DATABASE_URL or REDIS_URL are missing.
func Load() (Config, error) {
	port, err := envInt("PORT", 8080)
	if err != nil {
		return Config{}, fmt.Errorf("invalid PORT: %w", err)
	}
	if port <= 0 || port > 65535 {
		return Config{}, fmt.Errorf("invalid PORT: must be between 1 and 65535, got %d", port)
	}

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}

	redisURL := strings.TrimSpace(os.Getenv("REDIS_URL"))
	if redisURL == "" {
		return Config{}, fmt.Errorf("REDIS_URL is required")
	}

	originsRaw := envString("ALLOWED_ORIGINS", "http://localhost:5173")
	allowedOrigins := parseCSV(originsRaw)
	if len(allowedOrigins) == 0 {
		return Config{}, fmt.Errorf("ALLOWED_ORIGINS must contain at least one origin")
	}
	for _, o := range allowedOrigins {
		if o == "*" {
			return Config{}, fmt.Errorf("ALLOWED_ORIGINS must not contain wildcard '*'")
		}
	}

	trustProxy, err := envBool("TRUST_PROXY", false)
	if err != nil {
		return Config{}, fmt.Errorf("invalid TRUST_PROXY: %w", err)
	}

	logLevel, err := parseLogLevel(envString("LOG_LEVEL", "info"))
	if err != nil {
		return Config{}, fmt.Errorf("invalid LOG_LEVEL: %w", err)
	}

	rateLimit, err := envInt("RATE_LIMIT_SESSION_PER_MIN", 10)
	if err != nil {
		return Config{}, fmt.Errorf("invalid RATE_LIMIT_SESSION_PER_MIN: %w", err)
	}
	if rateLimit <= 0 {
		return Config{}, fmt.Errorf("invalid RATE_LIMIT_SESSION_PER_MIN: must be > 0, got %d", rateLimit)
	}

	return Config{
		Port:                  port,
		DatabaseURL:           dbURL,
		RedisURL:              redisURL,
		AllowedOrigins:        allowedOrigins,
		TrustProxy:            trustProxy,
		LogLevel:              logLevel,
		RateLimitSessionPerMin: rateLimit,
	}, nil
}

func envString(key, fallback string) string {
	val, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(val) == "" {
		return fallback
	}
	return strings.TrimSpace(val)
}

func envInt(key string, fallback int) (int, error) {
	val, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(val) == "" {
		return fallback, nil
	}
	return strconv.Atoi(strings.TrimSpace(val))
}

func envBool(key string, fallback bool) (bool, error) {
	val, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(val) == "" {
		return fallback, nil
	}
	return strconv.ParseBool(strings.TrimSpace(val))
}

func parseCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(p), "/"))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("unknown level %q (expected debug, info, warn, error)", raw)
	}
}
