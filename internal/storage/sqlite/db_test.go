package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpen_AppliesMigrationsAndWAL(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "mediahub.db")

	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}

	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		_ = db.Close()
		t.Fatalf("read journal_mode: %v", err)
	}
	if strings.ToLower(journalMode) != "wal" {
		_ = db.Close()
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	var tableCount int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM sqlite_master
		WHERE type='table' AND name IN ('app_state', 'download_jobs', 'schema_migrations')
	`).Scan(&tableCount); err != nil {
		_ = db.Close()
		t.Fatalf("query sqlite_master: %v", err)
	}
	if tableCount != 3 {
		_ = db.Close()
		t.Fatalf("expected 3 tables after migrations, got %d", tableCount)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	// Повторное открытие должно быть идемпотентным.
	db2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite failed: %v", err)
	}
	_ = db2.Close()
}
