package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultLogLevel         = "info"
	defaultHealthAddr       = "127.0.0.1:8080"
	defaultDBPath           = "/data/mediahub.db"
	defaultMediaRoot        = "/media"
	defaultMinFreeDiskGB    = 10
	defaultMaxFileSizeBytes = 4 * 1024 * 1024 * 1024 // 4 GB
	defaultDownloadWorkers  = 1
	defaultHTTPTimeout      = 30 * time.Second
	defaultJellyfinURL      = "http://jellyfin:8096"
)

// Config содержит конфигурацию приложения MediaHub, загружаемую из переменных окружения.
type Config struct {
	LogLevel         slog.Level
	HealthAddr       string
	DBPath           string
	MediaRoot        string
	MinFreeDiskGB    uint64
	MaxFileSizeBytes int64
	DownloadWorkers  int
	HTTPTimeout      time.Duration

	// Параметры Telegram-бота (используются на этапе подключения tgbot).
	AllowedTelegramUserIDs []int64
	TGBotToken             string
	TGAPIID                int
	TGAPIHash              string
	TGProxyURL             string

	// Параметры Jellyfin (используются на этапе подключения интеграции).
	JellyfinURL    string
	JellyfinAPIKey string
}

// Load загружает и валидирует конфигурацию из переменных окружения процесса.
func Load() (Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup загружает и валидирует конфигурацию с помощью переданной функции чтения env.
// Выделена отдельно для удобного модульного тестирования без изменения глобального окружения.
func LoadFromLookup(lookup func(string) (string, bool)) (Config, error) {
	var err error
	cfg := Config{
		HealthAddr:       defaultHealthAddr,
		DBPath:           defaultDBPath,
		MediaRoot:        defaultMediaRoot,
		MinFreeDiskGB:    defaultMinFreeDiskGB,
		MaxFileSizeBytes: defaultMaxFileSizeBytes,
		DownloadWorkers:  defaultDownloadWorkers,
		HTTPTimeout:      defaultHTTPTimeout,
		JellyfinURL:      defaultJellyfinURL,
	}

	logLevelStr := getString(lookup, "LOG_LEVEL", defaultLogLevel)
	cfg.LogLevel, err = parseLogLevel(logLevelStr)
	if err != nil {
		return Config{}, fmt.Errorf("LOG_LEVEL: %w", err)
	}

	cfg.HealthAddr = getString(lookup, "HEALTH_ADDR", defaultHealthAddr)
	if strings.TrimSpace(cfg.HealthAddr) == "" {
		return Config{}, fmt.Errorf("HEALTH_ADDR must not be empty")
	}

	cfg.DBPath = getString(lookup, "DB_PATH", defaultDBPath)
	if strings.TrimSpace(cfg.DBPath) == "" {
		return Config{}, fmt.Errorf("DB_PATH must not be empty")
	}
	cfg.DBPath = filepath.Clean(cfg.DBPath)

	cfg.MediaRoot = getString(lookup, "MEDIA_ROOT", defaultMediaRoot)
	if strings.TrimSpace(cfg.MediaRoot) == "" {
		return Config{}, fmt.Errorf("MEDIA_ROOT must not be empty")
	}
	if !filepath.IsAbs(cfg.MediaRoot) {
		return Config{}, fmt.Errorf("MEDIA_ROOT must be an absolute path, got %q", cfg.MediaRoot)
	}
	cfg.MediaRoot = filepath.Clean(cfg.MediaRoot)

	if v, ok := lookupNonEmpty(lookup, "MIN_FREE_DISK_GB"); ok {
		parsed, err := strconv.ParseUint(v, 10, 64)
		if err != nil || parsed == 0 {
			return Config{}, fmt.Errorf("MIN_FREE_DISK_GB must be a positive integer, got %q", v)
		}
		cfg.MinFreeDiskGB = parsed
	}

	if v, ok := lookupNonEmpty(lookup, "MAX_FILE_SIZE_BYTES"); ok {
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil || parsed <= 0 {
			return Config{}, fmt.Errorf("MAX_FILE_SIZE_BYTES must be a positive integer, got %q", v)
		}
		cfg.MaxFileSizeBytes = parsed
	}

	if v, ok := lookupNonEmpty(lookup, "DOWNLOAD_WORKERS"); ok {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 1 || parsed > 4 {
			return Config{}, fmt.Errorf("DOWNLOAD_WORKERS must be between 1 and 4, got %q", v)
		}
		cfg.DownloadWorkers = parsed
	}

	if v, ok := lookupNonEmpty(lookup, "HTTP_TIMEOUT"); ok {
		parsed, err := time.ParseDuration(v)
		if err != nil || parsed <= 0 {
			return Config{}, fmt.Errorf("HTTP_TIMEOUT must be a positive duration, got %q", v)
		}
		cfg.HTTPTimeout = parsed
	}

	if v, ok := lookupNonEmpty(lookup, "ALLOWED_TELEGRAM_USER_IDS"); ok {
		ids, err := parseUserIDs(v)
		if err != nil {
			return Config{}, fmt.Errorf("ALLOWED_TELEGRAM_USER_IDS: %w", err)
		}
		cfg.AllowedTelegramUserIDs = ids
	}

	cfg.TGBotToken = strings.TrimSpace(getString(lookup, "TG_BOT_TOKEN", ""))
	if v, ok := lookupNonEmpty(lookup, "TG_API_ID"); ok {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed <= 0 {
			return Config{}, fmt.Errorf("TG_API_ID must be a positive integer, got %q", v)
		}
		cfg.TGAPIID = parsed
	}
	cfg.TGAPIHash = strings.TrimSpace(getString(lookup, "TG_API_HASH", ""))

	if v, ok := lookupNonEmpty(lookup, "TG_PROXY_URL"); ok {
		if err := validateURL(v, "socks5", "socks5h", "http", "https"); err != nil {
			return Config{}, fmt.Errorf("TG_PROXY_URL: %w", err)
		}
		cfg.TGProxyURL = v
	}

	if v, ok := lookupNonEmpty(lookup, "JELLYFIN_URL"); ok {
		if err := validateURL(v, "http", "https"); err != nil {
			return Config{}, fmt.Errorf("JELLYFIN_URL: %w", err)
		}
		cfg.JellyfinURL = strings.TrimRight(v, "/")
	}
	cfg.JellyfinAPIKey = strings.TrimSpace(getString(lookup, "JELLYFIN_API_KEY", ""))

	return cfg, nil
}

func getString(lookup func(string) (string, bool), key, fallback string) string {
	if v, ok := lookupNonEmpty(lookup, key); ok {
		return v
	}
	return fallback
}

func lookupNonEmpty(lookup func(string) (string, bool), key string) (string, bool) {
	v, ok := lookup(key)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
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
		return slog.LevelInfo, fmt.Errorf("unsupported level %q (expected debug, info, warn, error)", raw)
	}
}

func parseUserIDs(raw string) ([]int64, error) {
	parts := strings.Split(raw, ",")
	ids := make([]int64, 0, len(parts))
	seen := make(map[int64]struct{}, len(parts))
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid user id %q", p)
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no valid user IDs provided")
	}
	return ids, nil
}

func validateURL(raw string, allowedSchemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Host == "" {
		return fmt.Errorf("URL must include host")
	}
	scheme := strings.ToLower(u.Scheme)
	for _, allowed := range allowedSchemes {
		if scheme == allowed {
			return nil
		}
	}
	return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
}
