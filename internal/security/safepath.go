package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrInvalidPath возвращается при синтаксически некорректном или пустом пути.
	ErrInvalidPath = errors.New("invalid path")
	// ErrPathOutsideRoot возвращается при попытке выхода за пределы разрешённой корневой директории.
	ErrPathOutsideRoot = errors.New("path escapes root directory")
)

// PathJail ограничивает все файловые операции заданной корневой директорией (например, /media).
type PathJail struct {
	root string
}

// NewPathJail создаёт PathJail для корневой директории root.
// Корневая директория должна существовать и быть директорией.
func NewPathJail(root string) (*PathJail, error) {
	if strings.TrimSpace(root) == "" || strings.ContainsRune(root, '\x00') {
		return nil, fmt.Errorf("%w: empty or null root", ErrInvalidPath)
	}

	absRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return nil, fmt.Errorf("resolve root abs path: %w", err)
	}

	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("eval symlinks on root %q: %w", absRoot, err)
	}

	info, err := os.Stat(realRoot)
	if err != nil {
		return nil, fmt.Errorf("stat root %q: %w", realRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: root %q is not a directory", ErrInvalidPath, realRoot)
	}

	return &PathJail{root: realRoot}, nil
}

// Root возвращает канонический абсолютный путь корневой директории.
func (j *PathJail) Root() string {
	return j.root
}

// SafePath нормализует target, раскрывает симлинки существующих компонентов пути
// и гарантирует, что итоговый путь находится строго внутри корневой директории.
//
// target может быть относительным путём внутри root или абсолютным путём, начинающимся с root.
// Использование конечных несуществующих директорий/файлов поддерживается (например, для создания нового файла).
func (j *PathJail) SafePath(target string) (string, error) {
	if j == nil {
		return "", fmt.Errorf("%w: nil PathJail", ErrInvalidPath)
	}
	if strings.TrimSpace(target) == "" || strings.ContainsRune(target, '\x00') {
		return "", fmt.Errorf("%w: empty or null path", ErrInvalidPath)
	}

	var candidate string
	if filepath.IsAbs(target) {
		candidate = filepath.Clean(target)
	} else {
		candidate = filepath.Join(j.root, target)
	}

	// Первичная лексическая проверка до обращения к ФС:
	// защищает также случай, когда target был абсолютным путём вне j.root (например, /etc/passwd).
	if !isWithinRoot(j.root, candidate) {
		return "", fmt.Errorf("%w: %q is outside %q", ErrPathOutsideRoot, target, j.root)
	}

	resolved, err := resolvePathWithMissing(candidate)
	if err != nil {
		return "", err
	}

	if !isWithinRoot(j.root, resolved) {
		return "", fmt.Errorf("%w: %q resolves to %q outside %q", ErrPathOutsideRoot, target, resolved, j.root)
	}

	return resolved, nil
}

// resolvePathWithMissing находит ближайшего существующего предка, раскрывает на нём симлинки
// и присоединяет ещё не созданный хвост пути.
func resolvePathWithMissing(candidate string) (string, error) {
	curr := candidate
	var tail []string

	for {
		info, err := os.Lstat(curr)
		if err == nil {
			// Если существующий узел — симлинк, EvalSymlinks обязателен:
			// битый симлинк должен считаться ошибкой, чтобы нельзя было писать по ссылке наружу.
			realCurr, evalErr := filepath.EvalSymlinks(curr)
			if evalErr != nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return "", fmt.Errorf("%w: broken symlink at %q: %v", ErrPathOutsideRoot, curr, evalErr)
				}
				return "", fmt.Errorf("eval symlinks %q: %w", curr, evalErr)
			}

			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, realCurr)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...), nil
		}

		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("lstat %q: %w", curr, err)
		}

		parent := filepath.Dir(curr)
		if parent == curr {
			return "", fmt.Errorf("%w: no existing ancestor for %q", ErrInvalidPath, candidate)
		}
		tail = append(tail, filepath.Base(curr))
		curr = parent
	}
}

func isWithinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}
