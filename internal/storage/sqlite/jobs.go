package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kanef1/mediahub/internal/domain"
)

// JobRepository управляет очередью и историей загрузок в SQLite.
type JobRepository struct {
	db *sql.DB
}

// NewJobRepository создаёт репозиторий задач поверх открытого *sql.DB.
func NewJobRepository(db *sql.DB) (*JobRepository, error) {
	if db == nil {
		return nil, fmt.Errorf("db must not be nil")
	}
	return &JobRepository{db: db}, nil
}

// Create сохраняет новую задачу в таблицу download_jobs и возвращает её с присвоенным ID.
func (r *JobRepository) Create(ctx context.Context, job domain.DownloadJob) (domain.DownloadJob, error) {
	if job.Status == "" {
		job.Status = domain.JobStatusQueued
	}

	res, err := r.db.ExecContext(ctx, `
		INSERT INTO download_jobs (
			source_type, source_ref, status, category, title,
			target_path, temp_path, meta_json, total_bytes, downloaded_bytes, error_message
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(job.SourceType),
		job.SourceRef,
		string(job.Status),
		string(job.Category),
		job.Title,
		job.TargetPath,
		job.TempPath,
		job.MetaJSON,
		job.TotalBytes,
		job.DownloadedBytes,
		job.ErrorMessage,
	)
	if err != nil {
		return domain.DownloadJob{}, fmt.Errorf("insert download_job: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return domain.DownloadJob{}, fmt.Errorf("last insert id: %w", err)
	}
	return r.Get(ctx, id)
}

// Get возвращает задачу по ID или domain.ErrJobNotFound.
func (r *JobRepository) Get(ctx context.Context, id int64) (domain.DownloadJob, error) {
	row := r.db.QueryRowContext(ctx, selectJobColumns+` WHERE id = ?`, id)
	job, err := scanJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.DownloadJob{}, domain.ErrJobNotFound
		}
		return domain.DownloadJob{}, fmt.Errorf("get download_job %d: %w", id, err)
	}
	return job, nil
}

// ListActive возвращает задачи в статусах queued и downloading в порядке постановки в очередь.
func (r *JobRepository) ListActive(ctx context.Context) ([]domain.DownloadJob, error) {
	rows, err := r.db.QueryContext(ctx,
		selectJobColumns+` WHERE status IN (?, ?) ORDER BY id ASC`,
		string(domain.JobStatusQueued),
		string(domain.JobStatusDownloading),
	)
	if err != nil {
		return nil, fmt.Errorf("list active jobs: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()
	return scanJobs(rows)
}

// ListRecent возвращает последние задачи (активные и завершённые) для отображения истории.
func (r *JobRepository) ListRecent(ctx context.Context, limit int) ([]domain.DownloadJob, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := r.db.QueryContext(ctx,
		selectJobColumns+` ORDER BY id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list recent jobs: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()
	return scanJobs(rows)
}

// ClaimNextQueued атомарно выбирает следующую задачу из очереди и переводит её в статус downloading.
func (r *JobRepository) ClaimNextQueued(ctx context.Context) (domain.DownloadJob, bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.DownloadJob{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	row := tx.QueryRowContext(ctx,
		selectJobColumns+` WHERE status = ? ORDER BY id ASC LIMIT 1`,
		string(domain.JobStatusQueued),
	)
	job, err := scanJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.DownloadJob{}, false, nil
		}
		return domain.DownloadJob{}, false, fmt.Errorf("select queued job: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE download_jobs
		SET status = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		string(domain.JobStatusDownloading),
		job.ID,
	); err != nil {
		return domain.DownloadJob{}, false, fmt.Errorf("claim job %d: %w", job.ID, err)
	}

	if err := tx.Commit(); err != nil {
		return domain.DownloadJob{}, false, fmt.Errorf("commit claim tx: %w", err)
	}

	job.Status = domain.JobStatusDownloading
	return job, true, nil
}

// UpdateTempPath сохраняет путь к временному .part-файлу.
func (r *JobRepository) UpdateTempPath(ctx context.Context, id int64, tempPath string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET temp_path = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		tempPath, id,
	)
	if err != nil {
		return fmt.Errorf("update temp_path for job %d: %w", id, err)
	}
	return nil
}

// UpdateProgress обновляет количество скачанных и общих байт задачи.
func (r *JobRepository) UpdateProgress(ctx context.Context, id int64, downloaded, total int64) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET downloaded_bytes = ?, total_bytes = CASE WHEN ? > 0 THEN ? ELSE total_bytes END,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		downloaded, total, total, id,
	)
	if err != nil {
		return fmt.Errorf("update progress for job %d: %w", id, err)
	}
	return nil
}

// MarkCompleted помечает задачу как успешно завершённую и очищает temp_path.
func (r *JobRepository) MarkCompleted(ctx context.Context, id int64, targetPath string, totalBytes int64) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET status = ?, target_path = ?, temp_path = '',
		    total_bytes = CASE WHEN ? > 0 THEN ? ELSE total_bytes END,
		    downloaded_bytes = CASE WHEN ? > 0 THEN ? ELSE downloaded_bytes END,
		    error_message = '',
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		string(domain.JobStatusCompleted),
		targetPath,
		totalBytes, totalBytes,
		totalBytes, totalBytes,
		id,
	)
	if err != nil {
		return fmt.Errorf("mark completed job %d: %w", id, err)
	}
	return nil
}

// MarkFailed помечает задачу как завершившуюся с ошибкой и очищает temp_path.
func (r *JobRepository) MarkFailed(ctx context.Context, id int64, errMsg string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET status = ?, temp_path = '', error_message = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`,
		string(domain.JobStatusFailed), errMsg, id,
	)
	if err != nil {
		return fmt.Errorf("mark failed job %d: %w", id, err)
	}
	return nil
}

// MarkCancelled помечает задачу как отменённую пользователем (только если она ещё активна).
func (r *JobRepository) MarkCancelled(ctx context.Context, id int64, reason string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE download_jobs
		SET status = ?, temp_path = '', error_message = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status IN (?, ?)`,
		string(domain.JobStatusCancelled),
		reason,
		id,
		string(domain.JobStatusQueued),
		string(domain.JobStatusDownloading),
	)
	if err != nil {
		return fmt.Errorf("mark cancelled job %d: %w", id, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		// Проверяем, существует ли задача вообще.
		if _, getErr := r.Get(ctx, id); getErr != nil {
			return getErr
		}
		return domain.ErrJobNotCancellable
	}
	return nil
}

// RecoverInterrupted находит все задачи, зависшие в статусе downloading после аварийного завершения,
// переводит их в failed и возвращает их список для очистки .part-файлов.
func (r *JobRepository) RecoverInterrupted(ctx context.Context) ([]domain.DownloadJob, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin recovery tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	rows, err := tx.QueryContext(ctx,
		selectJobColumns+` WHERE status = ? ORDER BY id ASC`,
		string(domain.JobStatusDownloading),
	)
	if err != nil {
		return nil, fmt.Errorf("query interrupted jobs: %w", err)
	}
	jobs, scanErr := scanJobs(rows)
	_ = rows.Close()
	if scanErr != nil {
		return nil, scanErr
	}

	if len(jobs) > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE download_jobs
			SET status = ?, temp_path = '', error_message = 'interrupted by restart',
			    updated_at = CURRENT_TIMESTAMP
			WHERE status = ?`,
			string(domain.JobStatusFailed),
			string(domain.JobStatusDownloading),
		); err != nil {
			return nil, fmt.Errorf("update interrupted jobs: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit recovery tx: %w", err)
	}
	return jobs, nil
}

const selectJobColumns = `
	SELECT id, source_type, source_ref, status, category, title,
	       target_path, temp_path, meta_json, total_bytes, downloaded_bytes,
	       error_message, created_at, updated_at
	FROM download_jobs`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(s rowScanner) (domain.DownloadJob, error) {
	var (
		job        domain.DownloadJob
		sourceType string
		status     string
		category   string
	)
	err := s.Scan(
		&job.ID,
		&sourceType,
		&job.SourceRef,
		&status,
		&category,
		&job.Title,
		&job.TargetPath,
		&job.TempPath,
		&job.MetaJSON,
		&job.TotalBytes,
		&job.DownloadedBytes,
		&job.ErrorMessage,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	if err != nil {
		return domain.DownloadJob{}, err
	}
	job.SourceType = domain.SourceType(sourceType)
	job.Status = domain.JobStatus(status)
	job.Category = domain.Category(category)
	return job, nil
}

func scanJobs(rows *sql.Rows) ([]domain.DownloadJob, error) {
	var out []domain.DownloadJob
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan job: %w", err)
		}
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate jobs: %w", err)
	}
	return out, nil
}
