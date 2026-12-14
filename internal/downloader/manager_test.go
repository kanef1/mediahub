package downloader

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/security"
	"github.com/kanef1/mediahub/internal/storage/sqlite"
	"github.com/kanef1/mediahub/internal/sysmon"
)

type stubHandler struct {
	fn func(ctx context.Context, job domain.DownloadJob, dst io.Writer, onProgress ProgressFunc) (int64, error)
}

func (s *stubHandler) Download(ctx context.Context, job domain.DownloadJob, dst io.Writer, onProgress ProgressFunc) (int64, error) {
	return s.fn(ctx, job, dst, onProgress)
}

func newTestDownloader(t *testing.T, maxBytes int64, onComplete CompletionHook) (*Manager, *sqlite.JobRepository, string) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()

	mediaRoot := filepath.Join(tmp, "media")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatalf("mkdir mediaRoot: %v", err)
	}
	jail, err := security.NewPathJail(mediaRoot)
	if err != nil {
		t.Fatalf("NewPathJail: %v", err)
	}
	lib, err := library.NewManager(jail)
	if err != nil {
		t.Fatalf("library.NewManager: %v", err)
	}
	if err := lib.EnsureBaseDirs(); err != nil {
		t.Fatalf("EnsureBaseDirs: %v", err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	repo, err := sqlite.NewJobRepository(db)
	if err != nil {
		t.Fatalf("NewJobRepository: %v", err)
	}

	mon := sysmon.NewMonitor(jail.Root(), 0)
	mgr, err := NewManager(repo, jail, lib, mon, Options{
		Workers:          1,
		MaxFileSizeBytes: maxBytes,
		PollInterval:     50 * time.Millisecond,
		OnComplete:       onComplete,
	})
	if err != nil {
		t.Fatalf("downloader.NewManager: %v", err)
	}
	return mgr, repo, jail.Root()
}

func TestManager_SuccessAndCompletionHook(t *testing.T) {
	var (
		mu           sync.Mutex
		completedJob domain.DownloadJob
		doneCh       = make(chan struct{}, 1)
	)

	mgr, repo, root := newTestDownloader(t, 1024*1024, func(_ context.Context, job domain.DownloadJob) {
		mu.Lock()
		completedJob = job
		mu.Unlock()
		select {
		case doneCh <- struct{}{}:
		default:
		}
	})

	mgr.RegisterHandler(domain.SourceURL, &stubHandler{
		fn: func(_ context.Context, _ domain.DownloadJob, dst io.Writer, onProgress ProgressFunc) (int64, error) {
			data := []byte("hello-mediahub-video")
			n, err := dst.Write(data)
			if err != nil {
				return 0, err
			}
			onProgress(int64(n), int64(len(data)))
			return int64(n), nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mgr.Wait()
	}()
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	job, err := mgr.Enqueue(ctx, EnqueueRequest{
		SourceType:    domain.SourceURL,
		SourceRef:     "https://example.org/film.mp4",
		Category:      domain.CategoryMovies,
		Title:         "Film",
		TargetPath:    "movies/Film (2026)/Film (2026).mp4",
		ExpectedBytes: 20,
	})
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for completion hook")
	}

	got, err := repo.Get(ctx, job.ID)
	if err != nil {
		t.Fatalf("Get job failed: %v", err)
	}
	if got.Status != domain.JobStatusCompleted || got.TargetPath != "movies/Film (2026)/Film (2026).mp4" {
		t.Fatalf("unexpected completed job: %+v", got)
	}

	content, err := os.ReadFile(filepath.Join(root, "movies", "Film (2026)", "Film (2026).mp4"))
	if err != nil || string(content) != "hello-mediahub-video" {
		t.Fatalf("unexpected target file content: %q err=%v", string(content), err)
	}

	mu.Lock()
	hookID := completedJob.ID
	mu.Unlock()
	if hookID != job.ID {
		t.Fatalf("completion hook received job %d, want %d", hookID, job.ID)
	}
}

func TestManager_CancelActiveDownloadCleansPartFile(t *testing.T) {
	mgr, repo, root := newTestDownloader(t, 1024*1024, nil)

	started := make(chan struct{})
	mgr.RegisterHandler(domain.SourceTelegram, &stubHandler{
		fn: func(ctx context.Context, _ domain.DownloadJob, dst io.Writer, _ ProgressFunc) (int64, error) {
			_, _ = dst.Write([]byte("partial-chunk"))
			close(started)
			<-ctx.Done()
			return 0, ctx.Err()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mgr.Wait()
	}()
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	job, err := mgr.Enqueue(ctx, EnqueueRequest{
		SourceType: domain.SourceTelegram,
		SourceRef:  "tg:doc:1",
		Title:      "Big Show",
		TargetPath: "series/Big Show/Season 01/Big Show S01E01.mp4",
	})
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	<-started
	if err := mgr.Cancel(ctx, job.ID); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := repo.Get(ctx, job.ID)
		if err == nil && got.Status == domain.JobStatusCancelled {
			entries, _ := os.ReadDir(filepath.Join(root, "downloads", "processing"))
			if len(entries) != 0 {
				t.Fatalf("expected .part cleanup after cancel, found %d files", len(entries))
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for job cancellation")
}

func TestManager_RejectsOversizedStreamAndRecoversStaleParts(t *testing.T) {
	mgr, repo, root := newTestDownloader(t, 10, nil)

	// Создаём бесхозный .part-файл, имитируя аварийный рестарт.
	stalePart := filepath.Join(root, "downloads", "processing", "stale.part")
	if err := os.WriteFile(stalePart, []byte("orphan"), 0o644); err != nil {
		t.Fatalf("write stale part: %v", err)
	}

	mgr.RegisterHandler(domain.SourceURL, &stubHandler{
		fn: func(_ context.Context, _ domain.DownloadJob, dst io.Writer, _ ProgressFunc) (int64, error) {
			_, err := dst.Write([]byte("0123456789-overflow"))
			return 0, err
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mgr.Wait()
	}()
	if err := mgr.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if _, err := os.Stat(stalePart); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale .part file to be removed on Start, got err=%v", err)
	}

	// 1. Заранее известный превышенный размер отклоняется сразу при Enqueue.
	if _, err := mgr.Enqueue(ctx, EnqueueRequest{
		SourceType:    domain.SourceURL,
		SourceRef:     "https://example.org/huge.mp4",
		ExpectedBytes: 100,
	}); !errors.Is(err, domain.ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge on Enqueue, got: %v", err)
	}

	// 2. Поток, превысивший лимит во время записи, останавливается limitedWriter'ом.
	job, err := mgr.Enqueue(ctx, EnqueueRequest{
		SourceType: domain.SourceURL,
		SourceRef:  "https://example.org/unknown-size.mp4",
		TargetPath: "movies/Overflow/Overflow.mp4",
	})
	if err != nil {
		t.Fatalf("Enqueue unknown-size failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := repo.Get(ctx, job.ID)
		if err == nil && got.Status == domain.JobStatusFailed {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for oversized stream to fail")
}
