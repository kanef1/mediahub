package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStateRepository_CRUD(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	defer func() { _ = db.Close() }()

	repo, err := NewStateRepository(db)
	if err != nil {
		t.Fatalf("NewStateRepository failed: %v", err)
	}

	if _, ok, err := repo.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("expected missing key, got ok=%v err=%v", ok, err)
	}

	if err := repo.Set(ctx, "season:1", `{"season":1}`); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	val, ok, err := repo.Get(ctx, "season:1")
	if err != nil || !ok || val != `{"season":1}` {
		t.Fatalf("unexpected Get result: val=%q ok=%v err=%v", val, ok, err)
	}

	if err := repo.Set(ctx, "season:1", `{"season":2}`); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	val, ok, err = repo.Get(ctx, "season:1")
	if err != nil || !ok || val != `{"season":2}` {
		t.Fatalf("unexpected updated Get result: val=%q ok=%v err=%v", val, ok, err)
	}

	if err := repo.Delete(ctx, "season:1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, ok, err := repo.Get(ctx, "season:1"); err != nil || ok {
		t.Fatalf("expected deleted key, got ok=%v err=%v", ok, err)
	}
}
