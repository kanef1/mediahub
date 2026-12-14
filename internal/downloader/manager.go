package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/security"
	"github.com/kanef1/mediahub/internal/storage/sqlite"
	"github.com/kanef1/mediahub/internal/sysmon"
)

// ProgressFunc принимает текущее число скачанных байт и общий размер (если известен, иначе <= 0).
type ProgressFunc func(downloadedBytes, totalBytes int64)

// Handler реализует скачивание из конкретного источника (Telegram или URL) в переданный writer.
type Handler interface {
	Download(ctx context.Context, job domain.DownloadJob, dst io.Writer, onProgress ProgressFunc) (totalBytes int64, err error)
}

// CompletionHook вызывается после успешного завершения загрузки и переноса файла.
type CompletionHook func(ctx context.Context, job domain.DownloadJob)

// Options задаёт параметры очереди загрузок.
type Options struct {
	Workers          int
	MaxFileSizeBytes int64
	PollInterval     time.Duration
	Logger           *slog.Logger
	OnComplete       CompletionHook
}

// EnqueueRequest описывает параметры постановки новой задачи в очередь.
type EnqueueRequest struct {
	SourceType    domain.SourceType
	SourceRef     string
	Category      domain.Category
	Title         string
	TargetPath    string
	MetaJSON      string
	ExpectedBytes int64
}

// Manager управляет очередью загрузок в SQLite, пулом воркеров, отменой задач и очисткой .part.
type Manager struct {
	repo    *sqlite.JobRepository
	jail    *security.PathJail
	lib     *library.Manager
	mon     *sysmon.Monitor
	opts    Options
	logger  *slog.Logger
	notifyC chan struct{}

	mu            sync.Mutex
	handlers      map[domain.SourceType]Handler
	activeCancels map[int64]context.CancelFunc
	userCancelled map[int64]struct{}
	wg            sync.WaitGroup
}

// NewManager создаёт менеджер загрузок.
func NewManager(
	repo *sqlite.JobRepository,
	jail *security.PathJail,
	lib *library.Manager,
	mon *sysmon.Monitor,
	opts Options,
) (*Manager, error) {
	if repo == nil || jail == nil || lib == nil || mon == nil {
		return nil, fmt.Errorf("downloader dependencies must not be nil")
	}
	if opts.Workers < 1 {
		opts.Workers = 1
	}
	if opts.MaxFileSizeBytes <= 0 {
		opts.MaxFileSizeBytes = 4 * 1024 * 1024 * 1024
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Manager{
		repo:          repo,
		jail:          jail,
		lib:           lib,
		mon:           mon,
		opts:          opts,
		logger:        logger,
		notifyC:       make(chan struct{}, 1),
		handlers:      make(map[domain.SourceType]Handler),
		activeCancels: make(map[int64]context.CancelFunc),
		userCancelled: make(map[int64]struct{}),
	}, nil
}

// RegisterHandler регистрирует обработчик для указанного типа источника.
func (m *Manager) RegisterHandler(sourceType domain.SourceType, h Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[sourceType] = h
}

// Start восстанавливает незавершённые задачи после прошлого запуска и запускает пул воркеров.
func (m *Manager) Start(ctx context.Context) error {
	if err := m.Recover(ctx); err != nil {
		return fmt.Errorf("recover downloads: %w", err)
	}

	for i := 0; i < m.opts.Workers; i++ {
		workerID := i + 1
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.workerLoop(ctx, workerID)
		}()
	}

	m.signalWorkers()
	return nil
}

// Wait ожидает завершения всех воркеров после отмены контекста Start.
func (m *Manager) Wait() {
	m.wg.Wait()
}

// Recover помечает зависшие downloading-задачи как failed и удаляет оставшиеся .part-файлы.
func (m *Manager) Recover(ctx context.Context) error {
	interrupted, err := m.repo.RecoverInterrupted(ctx)
	if err != nil {
		return err
	}
	for _, job := range interrupted {
		if job.TempPath != "" {
			m.removeSafeFile(job.TempPath)
		}
		m.logger.Warn("recovered interrupted download job", "job_id", job.ID, "temp_path", job.TempPath)
	}

	// Дополнительно очищаем все бесхозные *.part файлы в downloads/processing.
	procAbs, err := m.jail.SafePath(filepath.Join("downloads", "processing"))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(procAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read processing dir: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".part") {
			continue
		}
		rel := filepath.Join("downloads", "processing", entry.Name())
		m.removeSafeFile(rel)
		m.logger.Info("cleaned stale part file", "path", rel)
	}
	return nil
}

// Enqueue валидирует ограничения размера/диска и ставит задачу в очередь SQLite.
func (m *Manager) Enqueue(ctx context.Context, req EnqueueRequest) (domain.DownloadJob, error) {
	if req.SourceType == "" || strings.TrimSpace(req.SourceRef) == "" {
		return domain.DownloadJob{}, fmt.Errorf("source type and source ref are required")
	}

	if req.ExpectedBytes > 0 {
		if req.ExpectedBytes > m.opts.MaxFileSizeBytes {
			return domain.DownloadJob{}, fmt.Errorf(
				"%w: %d > %d bytes",
				domain.ErrFileTooLarge,
				req.ExpectedBytes,
				m.opts.MaxFileSizeBytes,
			)
		}
		if _, err := m.mon.CheckDiskSpace(req.ExpectedBytes); err != nil {
			return domain.DownloadJob{}, err
		}
	} else {
		// Проверяем хотя бы наличие обязательного резерва MIN_FREE_DISK_GB.
		if _, err := m.mon.CheckDiskSpace(0); err != nil {
			return domain.DownloadJob{}, err
		}
	}

	job, err := m.repo.Create(ctx, domain.DownloadJob{
		SourceType: req.SourceType,
		SourceRef:  req.SourceRef,
		Status:     domain.JobStatusQueued,
		Category:   req.Category,
		Title:      req.Title,
		TargetPath: filepath.ToSlash(strings.TrimSpace(req.TargetPath)),
		MetaJSON:   req.MetaJSON,
		TotalBytes: req.ExpectedBytes,
	})
	if err != nil {
		return domain.DownloadJob{}, err
	}

	m.signalWorkers()
	return job, nil
}

// Cancel отменяет активную (через context.CancelFunc) или ожидающую в очереди задачу.
func (m *Manager) Cancel(ctx context.Context, jobID int64) error {
	m.mu.Lock()
	cancel, active := m.activeCancels[jobID]
	if active {
		m.userCancelled[jobID] = struct{}{}
	}
	m.mu.Unlock()

	if active {
		cancel()
		return nil
	}

	return m.repo.MarkCancelled(ctx, jobID, "cancelled by user")
}

// ListActive возвращает активные и ожидающие задачи.
func (m *Manager) ListActive(ctx context.Context) ([]domain.DownloadJob, error) {
	return m.repo.ListActive(ctx)
}

// ListRecent возвращает последние задачи истории.
func (m *Manager) ListRecent(ctx context.Context, limit int) ([]domain.DownloadJob, error) {
	return m.repo.ListRecent(ctx, limit)
}

func (m *Manager) signalWorkers() {
	select {
	case m.notifyC <- struct{}{}:
	default:
	}
}

func (m *Manager) workerLoop(ctx context.Context, workerID int) {
	ticker := time.NewTicker(m.opts.PollInterval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}

		job, ok, err := m.repo.ClaimNextQueued(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.logger.Error("claim next queued job failed", "worker_id", workerID, "error", err)
		} else if ok {
			m.processJob(ctx, workerID, job)
			// Сразу проверяем следующую задачу без ожидания тикера.
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-m.notifyC:
		case <-ticker.C:
		}
	}
}

func (m *Manager) processJob(parentCtx context.Context, workerID int, job domain.DownloadJob) {
	handler := m.getHandler(job.SourceType)
	if handler == nil {
		m.failJob(job, fmt.Sprintf("no handler registered for source %q", job.SourceType))
		return
	}

	// Повторная проверка квоты диска непосредственно перед началом скачивания.
	checkBytes := job.TotalBytes
	if checkBytes < 0 {
		checkBytes = 0
	}
	if _, err := m.mon.CheckDiskSpace(checkBytes); err != nil {
		m.failJob(job, err.Error())
		return
	}

	tempRel := filepath.ToSlash(filepath.Join("downloads", "processing", fmt.Sprintf("job-%d.part", job.ID)))
	tempAbs, err := m.jail.SafePath(tempRel)
	if err != nil {
		m.failJob(job, fmt.Sprintf("resolve temp path: %v", err))
		return
	}
	if err := os.MkdirAll(filepath.Dir(tempAbs), 0o755); err != nil {
		m.failJob(job, fmt.Sprintf("create processing dir: %v", err))
		return
	}

	dbCtx := context.Background()
	if err := m.repo.UpdateTempPath(dbCtx, job.ID, tempRel); err != nil {
		m.failJob(job, fmt.Sprintf("save temp path: %v", err))
		return
	}

	f, err := os.OpenFile(tempAbs, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		m.failJob(job, fmt.Sprintf("open part file: %v", err))
		return
	}

	jobCtx, cancel := context.WithCancel(parentCtx)
	m.registerActiveCancel(job.ID, cancel)
	defer func() {
		cancel()
		m.unregisterActiveCancel(job.ID)
	}()

	lw := &limitedWriter{
		dst: f,
		max: m.opts.MaxFileSizeBytes,
	}

	var lastProgressAt time.Time
	onProgress := func(downloaded, total int64) {
		now := time.Now()
		if now.Sub(lastProgressAt) < 500*time.Millisecond && (total <= 0 || downloaded < total) {
			return
		}
		lastProgressAt = now
		_ = m.repo.UpdateProgress(dbCtx, job.ID, downloaded, total)
	}

	m.logger.Info("starting download job", "worker_id", workerID, "job_id", job.ID, "source", job.SourceType)
	totalBytes, dlErr := handler.Download(jobCtx, job, lw, onProgress)
	closeErr := f.Close()
	if dlErr == nil && closeErr != nil {
		dlErr = fmt.Errorf("close part file: %w", closeErr)
	}

	if dlErr != nil {
		m.removeSafeFile(tempRel)
		if m.consumeUserCancel(job.ID) {
			_ = m.repo.MarkCancelled(dbCtx, job.ID, "cancelled by user")
			m.logger.Info("download job cancelled", "job_id", job.ID)
			return
		}
		if parentCtx.Err() != nil {
			_ = m.repo.MarkFailed(dbCtx, job.ID, "interrupted by shutdown")
			return
		}
		m.failJob(job, dlErr.Error())
		return
	}

	if totalBytes <= 0 {
		totalBytes = lw.written
	}

	targetRel := strings.TrimSpace(job.TargetPath)
	if targetRel == "" {
		baseName := fmt.Sprintf("job-%d.bin", job.ID)
		if job.Title != "" {
			if clean := library.SanitizeName(job.Title); clean != "" {
				baseName = clean
			}
		}
		targetRel = filepath.ToSlash(filepath.Join("downloads", "completed", baseName))
	}

	if err := m.lib.Move(tempRel, targetRel); err != nil {
		m.removeSafeFile(tempRel)
		m.failJob(job, fmt.Sprintf("move completed file: %v", err))
		return
	}

	if err := m.repo.MarkCompleted(dbCtx, job.ID, targetRel, totalBytes); err != nil {
		m.logger.Error("mark job completed failed", "job_id", job.ID, "error", err)
		return
	}

	m.logger.Info("download job completed", "job_id", job.ID, "target_path", targetRel, "bytes", totalBytes)
	if m.opts.OnComplete != nil {
		completedJob, getErr := m.repo.Get(dbCtx, job.ID)
		if getErr == nil {
			m.opts.OnComplete(parentCtx, completedJob)
		}
	}
}

func (m *Manager) getHandler(sourceType domain.SourceType) Handler {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handlers[sourceType]
}

func (m *Manager) registerActiveCancel(jobID int64, cancel context.CancelFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeCancels[jobID] = cancel
}

func (m *Manager) unregisterActiveCancel(jobID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.activeCancels, jobID)
}

func (m *Manager) consumeUserCancel(jobID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.userCancelled[jobID]
	if ok {
		delete(m.userCancelled, jobID)
	}
	return ok
}

func (m *Manager) failJob(job domain.DownloadJob, msg string) {
	m.logger.Warn("download job failed", "job_id", job.ID, "error", msg)
	_ = m.repo.MarkFailed(context.Background(), job.ID, msg)
}

func (m *Manager) removeSafeFile(relPath string) {
	abs, err := m.jail.SafePath(relPath)
	if err != nil {
		return
	}
	_ = os.Remove(abs)
}

type limitedWriter struct {
	dst     io.Writer
	max     int64
	written int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.written >= w.max {
		return 0, domain.ErrFileTooLarge
	}
	remaining := w.max - w.written
	if int64(len(p)) > remaining {
		n, err := w.dst.Write(p[:remaining])
		w.written += int64(n)
		if err != nil {
			return n, err
		}
		return n, domain.ErrFileTooLarge
	}
	n, err := w.dst.Write(p)
	w.written += int64(n)
	return n, err
}
