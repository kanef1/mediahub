package metadata

import (
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/library"
)

// ParseResult содержит распознанную спецификацию медиафайла и источник совпадения.
type ParseResult struct {
	Spec       domain.MediaSpec
	Recognized bool
	Source     string // "filename", "caption", "mp4_title"
	RawMatched string
}

var (
	reSeasonEpisode = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])s(\d{1,2})[\s._\-]?e(\d{1,3})(?:$|[\s._\-\)\]])`)
	reAltEpisode    = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(\d{1,2})x(\d{1,3})(?:$|[\s._\-\)\]])`)
	reYear          = regexp.MustCompile(`(?:^|[\s._\-\(\[])((?:19|20)\d{2})(?:$|[\s._\-\)\]])`)
	reReleaseTag    = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(2160p|1080p|720p|480p|4k|uhd|web[\s._\-]?dl|webrip|bluray|bdrip|hdrip|remux|sdr|hdr10?|dv|hevc|h[\s.]?26[45]|x26[45]|av1|aac|ac3|eac3|dts)(?:$|[\s._\-\)\]])`)
	reRandomName    = regexp.MustCompile(`(?i)^(?:[a-z]{1,4}\d{2,}|img_\d+|vid_\d+|video_\d[\d\-_]*|document_\d+|file_\d+|[0-9a-f]{8,}|[0-9_\-]+)$`)
)

// ParseChain пытается распознать медиа по цепочке:
// 1) имя файла, 2) подпись сообщения (caption), 3) встроенный MP4-тег title (©nam).
func ParseChain(filename, caption string, mp4Reader io.ReadSeeker) ParseResult {
	ext := extractExt(filename)

	if res := ParseText(filename); res.Recognized {
		res.Source = "filename"
		if res.Spec.Ext == "" {
			res.Spec.Ext = ext
		}
		return res
	}

	if strings.TrimSpace(caption) != "" {
		if res := ParseText(caption); res.Recognized {
			res.Source = "caption"
			if res.Spec.Ext == "" {
				res.Spec.Ext = ext
			}
			return res
		}
	}

	if mp4Reader != nil {
		if mp4Title, err := ExtractMP4Title(mp4Reader); err == nil && mp4Title != "" {
			if res := ParseText(mp4Title); res.Recognized || res.Spec.Title != "" {
				res.Recognized = res.Spec.Title != ""
				res.Source = "mp4_title"
				if res.Spec.Ext == "" {
					res.Spec.Ext = ext
				}
				return res
			}
		}
	}

	return ParseResult{
		Spec: domain.MediaSpec{
			Ext: ext,
		},
		Recognized: false,
	}
}

// ParseText извлекает название, год, сезон/серию и предполагаемую категорию (movies или series).
func ParseText(raw string) ParseResult {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ParseResult{}
	}

	ext := extractExt(trimmed)
	work := trimmed
	if ext != "" {
		work = strings.TrimSuffix(work, filepath.Ext(work))
	}

	var (
		season   int
		episode  int
		year     int
		cutIndex = len(work)
	)

	if loc := reSeasonEpisode.FindStringSubmatchIndex(work); loc != nil {
		season, _ = strconv.Atoi(work[loc[2]:loc[3]])
		episode, _ = strconv.Atoi(work[loc[4]:loc[5]])
		if loc[0] < cutIndex {
			cutIndex = loc[0]
		}
	} else if loc := reAltEpisode.FindStringSubmatchIndex(work); loc != nil {
		season, _ = strconv.Atoi(work[loc[2]:loc[3]])
		episode, _ = strconv.Atoi(work[loc[4]:loc[5]])
		if loc[0] < cutIndex {
			cutIndex = loc[0]
		}
	}

	if loc := reYear.FindStringSubmatchIndex(work); loc != nil {
		y, _ := strconv.Atoi(work[loc[2]:loc[3]])
		if y >= 1900 && y <= 2100 {
			year = y
			if loc[0] < cutIndex {
				cutIndex = loc[0]
			}
		}
	}

	if loc := reReleaseTag.FindStringIndex(work); loc != nil && loc[0] < cutIndex {
		cutIndex = loc[0]
	}

	rawTitle := strings.TrimSpace(work[:cutIndex])
	title := cleanTitle(rawTitle)

	category := domain.CategoryMovies
	if season > 0 && episode > 0 {
		category = domain.CategorySeries
	}

	// Проверяем, не является ли исходная строка случайным техническим именем вроде rw172.mp4.
	recognized := isLikelyRecognized(rawTitle, title, year, season, episode)

	return ParseResult{
		Spec: domain.MediaSpec{
			Category: category,
			Title:    title,
			Year:     year,
			Season:   season,
			Episode:  episode,
			Ext:      ext,
		},
		Recognized: recognized,
		RawMatched: trimmed,
	}
}

func isLikelyRecognized(rawTitle, clean string, year, season, episode int) bool {
	if clean == "" {
		return false
	}
	if season > 0 && episode > 0 {
		return true
	}
	if year > 0 {
		return true
	}
	compact := strings.ReplaceAll(strings.TrimSpace(rawTitle), " ", "")
	if reRandomName.MatchString(compact) {
		return false
	}
	// Если без года и без SxxExx осталось одно короткое слово с цифрами или < 2 символов — не считаем уверенным.
	if len([]rune(clean)) < 2 {
		return false
	}
	return strings.Contains(clean, " ") || !hasDigits(clean)
}

func hasDigits(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func cleanTitle(raw string) string {
	// Заменяем разделители-точки и подчёркивания на пробелы, сохраняя знаки вроде '!' или '\''.
	replaced := strings.NewReplacer(".", " ", "_", " ").Replace(raw)
	replaced = strings.Trim(replaced, " -([")
	return library.SanitizeName(replaced)
}

func extractExt(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".mp4", ".mkv", ".avi", ".mov", ".webm", ".m4v", ".ts":
		return ext
	default:
		return ""
	}
}
