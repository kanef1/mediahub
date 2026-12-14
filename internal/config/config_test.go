package config

import (
	"log/slog"
	"testing"
	"time"
)

func mapLookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

func TestLoadFromLookup_Defaults(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(map[string]string{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("expected info log level, got %v", cfg.LogLevel)
	}
	if cfg.HealthAddr != "127.0.0.1:8080" {
		t.Fatalf("unexpected HealthAddr: %q", cfg.HealthAddr)
	}
	if cfg.DBPath != "/data/mediahub.db" {
		t.Fatalf("unexpected DBPath: %q", cfg.DBPath)
	}
	if cfg.MediaRoot != "/media" {
		t.Fatalf("unexpected MediaRoot: %q", cfg.MediaRoot)
	}
	if cfg.MinFreeDiskGB != 10 {
		t.Fatalf("unexpected MinFreeDiskGB: %d", cfg.MinFreeDiskGB)
	}
	if cfg.DownloadWorkers != 1 {
		t.Fatalf("unexpected DownloadWorkers: %d", cfg.DownloadWorkers)
	}
	if cfg.HTTPTimeout != 30*time.Second {
		t.Fatalf("unexpected HTTPTimeout: %v", cfg.HTTPTimeout)
	}
}

func TestLoadFromLookup_ValidCustomValues(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(map[string]string{
		"LOG_LEVEL":                 "debug",
		"HEALTH_ADDR":               ":9090",
		"DB_PATH":                   "/tmp/test.db",
		"MEDIA_ROOT":                "/srv/media/",
		"MIN_FREE_DISK_GB":          "20",
		"MAX_FILE_SIZE_BYTES":       "1048576",
		"DOWNLOAD_WORKERS":          "2",
		"HTTP_TIMEOUT":              "45s",
		"ALLOWED_TELEGRAM_USER_IDS": "111, 222, 111",
		"TG_BOT_TOKEN":              "123:abc",
		"TG_API_ID":                 "12345",
		"TG_API_HASH":               "deadbeef",
		"TG_PROXY_URL":              "socks5://127.0.0.1:1080",
		"JELLYFIN_URL":              "http://jellyfin:8096/",
		"JELLYFIN_API_KEY":          "secret",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("expected debug log level, got %v", cfg.LogLevel)
	}
	if cfg.MediaRoot != "/srv/media" {
		t.Fatalf("expected cleaned MediaRoot, got %q", cfg.MediaRoot)
	}
	if len(cfg.AllowedTelegramUserIDs) != 2 || cfg.AllowedTelegramUserIDs[0] != 111 || cfg.AllowedTelegramUserIDs[1] != 222 {
		t.Fatalf("unexpected AllowedTelegramUserIDs: %v", cfg.AllowedTelegramUserIDs)
	}
	if cfg.JellyfinURL != "http://jellyfin:8096" {
		t.Fatalf("expected trimmed JellyfinURL, got %q", cfg.JellyfinURL)
	}
}

func TestLoadFromLookup_InvalidValues(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"invalid log level", map[string]string{"LOG_LEVEL": "trace"}},
		{"relative media root", map[string]string{"MEDIA_ROOT": "relative/media"}},
		{"zero min free disk", map[string]string{"MIN_FREE_DISK_GB": "0"}},
		{"too many workers", map[string]string{"DOWNLOAD_WORKERS": "8"}},
		{"invalid user id", map[string]string{"ALLOWED_TELEGRAM_USER_IDS": "123,abc"}},
		{"bad proxy scheme", map[string]string{"TG_PROXY_URL": "ftp://proxy:21"}},
		{"bad jellyfin url", map[string]string{"JELLYFIN_URL": "not-a-url"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFromLookup(mapLookup(tc.env)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
