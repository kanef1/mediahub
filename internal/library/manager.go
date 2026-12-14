package library

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/security"
)

// Entry описывает файл или директорию внутри /media для команды /files и навигации.
type Entry struct {
	Name      string
	RelPath   string
	IsDir     bool
	SizeBytes int64
	ModTime   time.Time
}

// Manager управляет файловой структурой медиатеки строго внутри security.PathJail.
type Manager struct {
	jail *security.PathJail
}

// NewManager создаёт менеджер медиатеки поверх переданного PathJail.
func NewManager(jail *security.PathJail) (*Manager, error) {
	if jail == nil {
		return nil, fmt.Errorf("path jail must not be nil")
	}
	return &Manager{jail: jail}, nil
}

// EnsureBaseDirs создаёт обязательную структуру директорий в корне /media.
func (m *Manager) EnsureBaseDirs() error {
	dirs := []string{
		string(domain.CategoryMovies),
		string(domain.CategorySeries),
		string(domain.CategoryCartoons),
		string(domain.CategoryDocumentaries),
		filepath.Join("downloads", "processing"),
		filepath.Join("downloads", "completed"),
	}

	for _, rel := range dirs {
		abs, err := m.jail.SafePath(rel)
		if err != nil {
			return fmt.Errorf("resolve base dir %q: %w", rel, err)
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return fmt.Errorf("create base dir %q: %w", abs, err)
		}
	}
	return nil
}

// BuildRelativePath формирует относительный путь по стандарту Jellyfin.
func BuildRelativePath(spec domain.MediaSpec) (string, error) {
	if !spec.Category.IsValid() {
		return "", fmt.Errorf("%w: %q", domain.ErrInvalidCategory, spec.Category)
	}

	title := SanitizeName(spec.Title)
	if title == "" {
		return "", fmt.Errorf("%w: empty title", domain.ErrInvalidMediaSpec)
	}

	ext, err := normalizeExt(spec.Ext)
	if err != nil {
		return "", err
	}

	baseName := title
	if spec.Year > 0 {
		baseName = fmt.Sprintf("%s (%d)", title, spec.Year)
	}

	if spec.Category == domain.CategorySeries {
		if spec.Season < 1 || spec.Episode < 1 {
			return "", fmt.Errorf("%w: series requires season >= 1 and episode >= 1", domain.ErrInvalidMediaSpec)
		}
		seasonDir := fmt.Sprintf("Season %02d", spec.Season)
		fileName := fmt.Sprintf("%s S%02dE%02d%s", title, spec.Season, spec.Episode, ext)
		return filepath.Join(string(domain.CategorySeries), baseName, seasonDir, fileName), nil
	}

	return filepath.Join(string(spec.Category), baseName, baseName+ext), nil
}

// TargetPath возвращает безопасный абсолютный путь внутри jail и относительный путь для spec.
func (m *Manager) TargetPath(spec domain.MediaSpec) (absPath, relPath string, err error) {
	relPath, err = BuildRelativePath(spec)
	if err != nil {
		return "", "", err
	}
	absPath, err = m.jail.SafePath(relPath)
	if err != nil {
		return "", "", err
	}
	return absPath, relPath, nil
}

// List возвращает содержимое каталога relPath (или корня, если relPath пустой / ".").
func (m *Manager) List(relPath string) ([]Entry, error) {
	absDir, normRel, err := m.resolveDirTarget(relPath)
	if err != nil {
		return nil, err
	}

	dirEntries, err := os.ReadDir(absDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %q", domain.ErrNotFound, normRel)
		}
		return nil, fmt.Errorf("read dir %q: %w", normRel, err)
	}

	out := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		info, err := de.Info()
		if err != nil {
			continue
		}
		entryRel := de.Name()
		if normRel != "" && normRel != "." {
			entryRel = filepath.Join(normRel, de.Name())
		}
		out = append(out, Entry{
			Name:      de.Name(),
			RelPath:   filepath.ToSlash(entryRel),
			IsDir:     de.IsDir(),
			SizeBytes: info.Size(),
			ModTime:   info.ModTime(),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})

	return out, nil
}

// ListSeries возвращает список папок сериалов внутри /media/series.
func (m *Manager) ListSeries() ([]Entry, error) {
	entries, err := m.List(string(domain.CategorySeries))
	if err != nil {
		return nil, err
	}
	dirs := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.IsDir {
			dirs = append(dirs, e)
		}
	}
	return dirs, nil
}

// Move переименовывает или перемещает файл/папку атомарно внутри /media.
func (m *Manager) Move(srcRel, dstRel string) error {
	srcAbs, err := m.jail.SafePath(srcRel)
	if err != nil {
		return err
	}
	if m.isProtectedAbs(srcAbs) {
		return fmt.Errorf("%w: cannot move %q", domain.ErrProtectedPath, srcRel)
	}
	if _, err := os.Lstat(srcAbs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %q", domain.ErrNotFound, srcRel)
		}
		return fmt.Errorf("stat %q: %w", srcRel, err)
	}

	dstAbs, err := m.jail.SafePath(dstRel)
	if err != nil {
		return err
	}
	if m.isProtectedAbs(dstAbs) {
		return fmt.Errorf("%w: cannot overwrite %q", domain.ErrProtectedPath, dstRel)
	}
	if _, err := os.Lstat(dstAbs); err == nil {
		return fmt.Errorf("destination %q already exists", dstRel)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat destination %q: %w", dstRel, err)
	}

	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
		return fmt.Errorf("create parent dir for %q: %w", dstRel, err)
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		return fmt.Errorf("rename %q -> %q: %w", srcRel, dstRel, err)
	}
	return nil
}

// Delete удаляет файл или директорию внутри /media, защищая системные корневые каталоги.
func (m *Manager) Delete(relPath string) error {
	targetAbs, err := m.jail.SafePath(relPath)
	if err != nil {
		return err
	}
	if m.isProtectedAbs(targetAbs) {
		return fmt.Errorf("%w: cannot delete %q", domain.ErrProtectedPath, relPath)
	}
	if _, err := os.Lstat(targetAbs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %q", domain.ErrNotFound, relPath)
		}
		return fmt.Errorf("stat %q: %w", relPath, err)
	}
	if err := os.RemoveAll(targetAbs); err != nil {
		return fmt.Errorf("remove %q: %w", relPath, err)
	}
	return nil
}

// PromoteToLibrary атомарно переносит скачанный файл в целевую папку Jellyfin согласно spec.
func (m *Manager) PromoteToLibrary(srcPath string, spec domain.MediaSpec) (absPath, relPath string, err error) {
	_, relPath, err = m.TargetPath(spec)
	if err != nil {
		return "", "", err
	}

	srcAbs, err := m.jail.SafePath(srcPath)
	if err != nil {
		return "", "", err
	}
	srcRel, err := filepath.Rel(m.jail.Root(), srcAbs)
	if err != nil {
		return "", "", err
	}

	if err := m.Move(srcRel, relPath); err != nil {
		return "", "", err
	}

	absPath, err = m.jail.SafePath(relPath)
	if err != nil {
		return "", "", err
	}
	return absPath, filepath.ToSlash(relPath), nil
}

func (m *Manager) resolveDirTarget(relPath string) (absPath, normRel string, err error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || trimmed == "." {
		return m.jail.Root(), ".", nil
	}
	absPath, err = m.jail.SafePath(trimmed)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(m.jail.Root(), absPath)
	if err != nil {
		return "", "", err
	}
	return absPath, rel, nil
}

func (m *Manager) isProtectedAbs(absPath string) bool {
	rel, err := filepath.Rel(m.jail.Root(), absPath)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	switch rel {
	case ".",
		"movies",
		"series",
		"cartoons",
		"documentaries",
		"downloads",
		"downloads/processing",
		"downloads/completed":
		return true
	default:
		return false
	}
}

// SanitizeName очищает имя файла или папки от небезопасных символов ФС.
func SanitizeName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))

	lastSpace := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			if !lastSpace {
				b.WriteRune(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteRune(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}

	cleaned := strings.Trim(b.String(), " .")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func normalizeExt(raw string) (string, error) {
	ext := strings.ToLower(strings.TrimSpace(raw))
	ext = strings.TrimPrefix(ext, ".")
	if ext == "" || strings.ContainsAny(ext, "/\\ \t\x00.") {
		return "", fmt.Errorf("%w: invalid extension %q", domain.ErrInvalidMediaSpec, raw)
	}
	return "." + ext, nil
}
