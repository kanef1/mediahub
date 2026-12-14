package domain

import (
	"errors"
	"fmt"
	"strings"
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

// MediaSpec описывает параметры медиафайла для раскладки по структуре Jellyfin.
type MediaSpec struct {
	Category Category
	Title    string
	Year     int
	Season   int
	Episode  int
	Ext      string
}
