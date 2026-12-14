package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrInvalidCategory возвращается при передаче неподдерживаемой категории медиатеки.
	ErrInvalidCategory = errors.New("invalid media category")
	// ErrInvalidMediaSpec возвращается при неполных или некорректных метаданных для построения пути.
	ErrInvalidMediaSpec = errors.New("invalid media specification")
	// ErrInsufficientDiskSpace возвращается, когда свободного места с учётом резерва недостаточно.
	ErrInsufficientDiskSpace = errors.New("insufficient disk space")
	// ErrProtectedPath возвращается при попытке удалить или переместить корневую/системную папку медиатеки.
	ErrProtectedPath = errors.New("operation not allowed on protected directory")
	// ErrNotFound возвращается, когда запрашиваемый файл, папка или ресурс не найден.
	ErrNotFound = errors.New("not found")
	// ErrNotConfigured возвращается при вызове интеграции без обязательной конфигурации (например, API-ключа).
	ErrNotConfigured = errors.New("integration is not configured")
	// ErrFileTooLarge возвращается, если размер загружаемого файла превышает MAX_FILE_SIZE_BYTES.
	ErrFileTooLarge = errors.New("file exceeds maximum allowed size")
	// ErrJobNotFound возвращается, если задача загрузки не найдена в базе данных.
	ErrJobNotFound = errors.New("download job not found")
	// ErrJobNotCancellable возвращается при попытке отменить уже завершённую задачу.
	ErrJobNotCancellable = errors.New("download job cannot be cancelled in its current state")
)

// Category определяет корневую категорию медиатеки в /media.
type Category string

const (
	CategoryMovies        Category = "movies"
	CategorySeries        Category = "series"
	CategoryCartoons      Category = "cartoons"
	CategoryDocumentaries Category = "documentaries"
)

// AllCategories возвращает список всех поддерживаемых категорий медиатеки.
func AllCategories() []Category {
	return []Category{
		CategoryMovies,
		CategorySeries,
		CategoryCartoons,
		CategoryDocumentaries,
	}
}

// ParseCategory валидирует и нормализует строковое представление категории.
func ParseCategory(raw string) (Category, error) {
	cat := Category(strings.ToLower(strings.TrimSpace(raw)))
	if !cat.IsValid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidCategory, raw)
	}
	return cat, nil
}

// IsValid проверяет, входит ли категория в разрешённый список.
func (c Category) IsValid() bool {
	switch c {
	case CategoryMovies, CategorySeries, CategoryCartoons, CategoryDocumentaries:
		return true
	default:
		return false
	}
}

// JobStatus отражает состояние задачи в очереди загрузок.
type JobStatus string

const (
	JobStatusQueued      JobStatus = "queued"
	JobStatusDownloading JobStatus = "downloading"
	JobStatusCompleted   JobStatus = "completed"
	JobStatusFailed      JobStatus = "failed"
	JobStatusCancelled   JobStatus = "cancelled"
)

// SourceType определяет источник загрузки медиафайла.
type SourceType string

const (
	SourceTelegram SourceType = "telegram"
	SourceURL      SourceType = "url"
)

// MediaSpec описывает параметры медиафайла для раскладки по структуре Jellyfin.
type MediaSpec struct {
	Category Category
	Title    string
	Year     int
	Season   int
	Episode  int
	Ext      string
}

// DownloadJob представляет задачу в общей очереди загрузок SQLite.
type DownloadJob struct {
	ID              int64
	SourceType      SourceType
	SourceRef       string
	Status          JobStatus
	Category        Category
	Title           string
	TargetPath      string
	TempPath        string
	MetaJSON        string
	TotalBytes      int64
	DownloadedBytes int64
	ErrorMessage    string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}
