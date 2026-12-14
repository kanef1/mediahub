package security

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPathJail_SafePath_ValidPaths(t *testing.T) {
	root := t.TempDir()
	moviesDir := filepath.Join(root, "movies")
	if err := os.MkdirAll(moviesDir, 0o755); err != nil {
		t.Fatalf("mkdir movies: %v", err)
	}

	jail, err := NewPathJail(root)
	if err != nil {
		t.Fatalf("NewPathJail failed: %v", err)
	}

	// 1. Существующая директория.
	got, err := jail.SafePath("movies")
	if err != nil {
		t.Fatalf("SafePath existing dir failed: %v", err)
	}
	wantMovies := filepath.Join(jail.Root(), "movies")
	if got != wantMovies {
		t.Fatalf("got %q, want %q", got, wantMovies)
	}

	// 2. Новый несуществующий файл и подкаталог.
	gotNew, err := jail.SafePath("series/Show (2026)/Season 01/Show S01E01.mp4")
	if err != nil {
		t.Fatalf("SafePath non-existent nested path failed: %v", err)
	}
	wantNew := filepath.Join(jail.Root(), "series", "Show (2026)", "Season 01", "Show S01E01.mp4")
	if gotNew != wantNew {
		t.Fatalf("got %q, want %q", gotNew, wantNew)
	}

	// 3. Абсолютный путь внутри root.
	gotAbs, err := jail.SafePath(filepath.Join(jail.Root(), "movies", "film.mp4"))
	if err != nil {
		t.Fatalf("SafePath abs inside root failed: %v", err)
	}
	wantAbs := filepath.Join(jail.Root(), "movies", "film.mp4")
	if gotAbs != wantAbs {
		t.Fatalf("got %q, want %q", gotAbs, wantAbs)
	}
}

func TestPathJail_SafePath_RejectsTraversalAndEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root, "movies"), 0o755); err != nil {
		t.Fatalf("mkdir movies: %v", err)
	}

	// Симлинк внутри root, указывающий наружу.
	escapeLink := filepath.Join(root, "movies", "escape_dir")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	// Битый симлинк, указывающий наружу.
	brokenLink := filepath.Join(root, "movies", "broken_escape")
	if err := os.Symlink(filepath.Join(outside, "nonexistent.mp4"), brokenLink); err != nil {
		t.Fatalf("create broken symlink: %v", err)
	}

	jail, err := NewPathJail(root)
	if err != nil {
		t.Fatalf("NewPathJail failed: %v", err)
	}

	cases := []struct {
		name   string
		target string
	}{
		{"empty", ""},
		{"null byte", "movies/film\x00.mp4"},
		{"parent traversal", "../etc/passwd"},
		{"nested traversal", "movies/../../etc/passwd"},
		{"absolute outside", "/etc/passwd"},
		{"sibling prefix trick", jail.Root() + "_evil/file.mp4"},
		{"symlink escape", "movies/escape_dir/secret.mp4"},
		{"broken symlink escape", "movies/broken_escape"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := jail.SafePath(tc.target)
			if err == nil {
				t.Fatalf("expected error for %q, got path %q", tc.target, got)
			}
			if !errors.Is(err, ErrPathOutsideRoot) && !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("unexpected error type: %v", err)
			}
		})
	}
}
