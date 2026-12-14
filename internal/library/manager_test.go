package library

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/security"
)

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	jail, err := security.NewPathJail(root)
	if err != nil {
		t.Fatalf("NewPathJail failed: %v", err)
	}
	mgr, err := NewManager(jail)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	if err := mgr.EnsureBaseDirs(); err != nil {
		t.Fatalf("EnsureBaseDirs failed: %v", err)
	}
	return mgr, jail.Root()
}

func TestBuildRelativePath(t *testing.T) {
	moviePath, err := BuildRelativePath(domain.MediaSpec{
		Category: domain.CategoryMovies,
		Title:    "Dune: Part Two?",
		Year:     2024,
		Ext:      "MP4",
	})
	if err != nil {
		t.Fatalf("BuildRelativePath movie failed: %v", err)
	}
	wantMovie := filepath.Join("movies", "Dune Part Two (2024)", "Dune Part Two (2024).mp4")
	if moviePath != wantMovie {
		t.Fatalf("got %q, want %q", moviePath, wantMovie)
	}

	seriesPath, err := BuildRelativePath(domain.MediaSpec{
		Category: domain.CategorySeries,
		Title:    "Ayda!",
		Year:     2026,
		Season:   1,
		Episode:  3,
		Ext:      ".mkv",
	})
	if err != nil {
		t.Fatalf("BuildRelativePath series failed: %v", err)
	}
	wantSeries := filepath.Join("series", "Ayda! (2026)", "Season 01", "Ayda! S01E03.mkv")
	if seriesPath != wantSeries {
		t.Fatalf("got %q, want %q", seriesPath, wantSeries)
	}

	if _, err := BuildRelativePath(domain.MediaSpec{
		Category: domain.CategorySeries,
		Title:    "Missing Episode",
		Season:   1,
		Ext:      ".mp4",
	}); !errors.Is(err, domain.ErrInvalidMediaSpec) {
		t.Fatalf("expected ErrInvalidMediaSpec, got %v", err)
	}
}

func TestManager_PromoteListMoveDelete(t *testing.T) {
	mgr, root := newTestManager(t)

	// Создаём временный файл в downloads/processing.
	tmpFile := filepath.Join(root, "downloads", "processing", "rw172.mp4")
	if err := os.WriteFile(tmpFile, []byte("video-bytes"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	absDst, relDst, err := mgr.PromoteToLibrary(tmpFile, domain.MediaSpec{
		Category: domain.CategorySeries,
		Title:    "Ayda",
		Year:     2026,
		Season:   1,
		Episode:  1,
		Ext:      ".mp4",
	})
	if err != nil {
		t.Fatalf("PromoteToLibrary failed: %v", err)
	}
	if _, err := os.Stat(absDst); err != nil {
		t.Fatalf("promoted file missing at %q: %v", absDst, err)
	}
	if relDst != "series/Ayda (2026)/Season 01/Ayda S01E01.mp4" {
		t.Fatalf("unexpected relDst: %q", relDst)
	}

	seriesDirs, err := mgr.ListSeries()
	if err != nil {
		t.Fatalf("ListSeries failed: %v", err)
	}
	if len(seriesDirs) != 1 || seriesDirs[0].Name != "Ayda (2026)" {
		t.Fatalf("unexpected seriesDirs: %+v", seriesDirs)
	}

	// Перемещение файла внутри /media.
	if err := mgr.Move(relDst, "series/Ayda (2026)/Season 01/Ayda S01E02.mp4"); err != nil {
		t.Fatalf("Move failed: %v", err)
	}

	// Нельзя удалить защищённую базовую папку.
	if err := mgr.Delete("series"); !errors.Is(err, domain.ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath on deleting series dir, got: %v", err)
	}

	// Можно удалить конкретный сериал.
	if err := mgr.Delete("series/Ayda (2026)"); err != nil {
		t.Fatalf("Delete show dir failed: %v", err)
	}

	entries, err := mgr.ListSeries()
	if err != nil {
		t.Fatalf("ListSeries after delete failed: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 series after delete, got %d", len(entries))
	}
}
