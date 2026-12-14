package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/kanef1/mediahub/internal/domain"
)

func TestJobRepository_LifecycleAndRecovery(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	defer func() { _ = db.Close() }()

	repo, err := NewJobRepository(db)
	if err != nil {
		t.Fatalf("NewJobRepository failed: %v", err)
	}

	j1, err := repo.Create(ctx, domain.DownloadJob{
		SourceType: domain.SourceURL,
		SourceRef:  "https://example.org/movie.mp4",
		Category:   domain.CategoryMovies,
		Title:      "Test Movie",
		TargetPath: "movies/Test Movie (2025)/Test Movie (2025).mp4",
		TotalBytes: 1024,
	})
	if err != nil {
		t.Fatalf("Create j1 failed: %v", err)
	}
	if j1.ID == 0 || j1.Status != domain.JobStatusQueued {
		t.Fatalf("unexpected j1: %+v", j1)
	}

	j2, err := repo.Create(ctx, domain.DownloadJob{
		SourceType: domain.SourceTelegram,
		SourceRef:  "tg:msg:42",
		Category:   domain.CategorySeries,
		Title:      "Show S01E01",
		TargetPath: "series/Show/Season 01/Show S01E01.mp4",
	})
	if err != nil {
		t.Fatalf("Create j2 failed: %v", err)
	}

	// ClaimNextQueued должен взять j1.
	claimed, ok, err := repo.ClaimNextQueued(ctx)
	if err != nil || !ok {
		t.Fatalf("ClaimNextQueued failed: ok=%v err=%v", ok, err)
	}
	if claimed.ID != j1.ID || claimed.Status != domain.JobStatusDownloading {
		t.Fatalf("unexpected claimed job: %+v", claimed)
	}

	if err := repo.UpdateTempPath(ctx, j1.ID, "downloads/processing/job-1.part"); err != nil {
		t.Fatalf("UpdateTempPath failed: %v", err)
	}
	if err := repo.UpdateProgress(ctx, j1.ID, 512, 1024); err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	// Отмена j2 пока он в очереди.
	if err := repo.MarkCancelled(ctx, j2.ID, "cancelled by user"); err != nil {
		t.Fatalf("MarkCancelled j2 failed: %v", err)
	}
	// Повторная отмена уже отменённой задачи -> ErrJobNotCancellable.
	if err := repo.MarkCancelled(ctx, j2.ID, "again"); !errors.Is(err, domain.ErrJobNotCancellable) {
		t.Fatalf("expected ErrJobNotCancellable, got: %v", err)
	}

	// Recovery при рестарте должен найти j1 в downloading и перевести в failed.
	recovered, err := repo.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("RecoverInterrupted failed: %v", err)
	}
	if len(recovered) != 1 || recovered[0].ID != j1.ID || recovered[0].TempPath != "downloads/processing/job-1.part" {
		t.Fatalf("unexpected recovered jobs: %+v", recovered)
	}

	j1After, err := repo.Get(ctx, j1.ID)
	if err != nil {
		t.Fatalf("Get j1After failed: %v", err)
	}
	if j1After.Status != domain.JobStatusFailed || j1After.TempPath != "" {
		t.Fatalf("expected j1 failed with empty temp_path, got %+v", j1After)
	}
}
