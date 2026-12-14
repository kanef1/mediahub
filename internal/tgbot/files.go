package tgbot

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/kanef1/mediahub/internal/library"
)

const filesPageSize = 10

func (b *Bot) showFilesDir(ctx context.Context, userID int64, editMsgID int, relPath string) error {
	return b.showFilesDirPage(ctx, userID, editMsgID, relPath, 0)
}

func (b *Bot) showFilesDirPage(ctx context.Context, userID int64, editMsgID int, relPath string, page int) error {
	cleaned := cleanRelPath(relPath)
	entries, err := b.opts.Library.List(cleaned)
	if err != nil {
		return err
	}

	if page < 0 {
		page = 0
	}
	start := page * filesPageSize
	if start >= len(entries) && len(entries) > 0 {
		page = (len(entries) - 1) / filesPageSize
		start = page * filesPageSize
	}
	end := start + filesPageSize
	if end > len(entries) {
		end = len(entries)
	}

	title := "/media"
	if cleaned != "." {
		title = "/media/" + cleaned
	}

	var lines []string
	lines = append(lines, fmt.Sprintf("📂 %s (%d элементов)", title, len(entries)))
	if len(entries) == 0 {
		lines = append(lines, "— папка пуста")
	}

	var rows [][]InlineButton
	for _, entry := range entries[start:end] {
		tok := b.savePathToken(entry.RelPath)
		if entry.IsDir {
			rows = append(rows, []InlineButton{{
				Text: "📁 " + truncateLabel(entry.Name, 36),
				Data: "f:cd:" + tok,
			}})
		} else {
			rows = append(rows, []InlineButton{{
				Text: fmt.Sprintf("🎬 %s (%s)", truncateLabel(entry.Name, 28), formatBytes(entry.SizeBytes)),
				Data: "f:item:" + tok,
			}})
		}
	}

	// Навигация пагинации.
	if len(entries) > filesPageSize {
		dirTok := b.savePathToken(cleaned)
		var nav []InlineButton
		if page > 0 {
			nav = append(nav, InlineButton{Text: "⬅️ Пред.", Data: fmt.Sprintf("f:pg:%s:%d", dirTok, page-1)})
		}
		if end < len(entries) {
			nav = append(nav, InlineButton{Text: "След. ➡️", Data: fmt.Sprintf("f:pg:%s:%d", dirTok, page+1)})
		}
		if len(nav) > 0 {
			rows = append(rows, nav)
		}
	}

	// Действия с текущей папкой (если это не корень) и кнопка "Наверх".
	var footer []InlineButton
	if cleaned != "." {
		parent := path.Dir(cleaned)
		if parent == "" {
			parent = "."
		}
		parentTok := b.savePathToken(parent)
		footer = append(footer, InlineButton{Text: "⬆️ Наверх", Data: "f:cd:" + parentTok})

		if !isProtectedRelPath(cleaned) {
			curTok := b.savePathToken(cleaned)
			footer = append(footer, InlineButton{Text: "⚙️ Папка", Data: "f:item:" + curTok})
		}
	}
	curTok := b.savePathToken(cleaned)
	footer = append(footer, InlineButton{Text: "🔄", Data: "f:cd:" + curTok})
	rows = append(rows, footer)

	text := strings.Join(lines, "\n")
	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) showFileActions(ctx context.Context, userID int64, editMsgID int, relPath string) error {
	cleaned := cleanRelPath(relPath)
	tok := b.savePathToken(cleaned)
	parent := path.Dir(cleaned)
	if parent == "" {
		parent = "."
	}
	parentTok := b.savePathToken(parent)

	text := fmt.Sprintf("Управление объектом:\n/media/%s", cleaned)
	rows := [][]InlineButton{
		{
			{Text: "✏️ Переименовать", Data: "f:ren:" + tok},
			{Text: "📦 Переместить", Data: "f:mv:" + tok},
		},
		{
			{Text: "🗑 Удалить", Data: "f:delask:" + tok},
			{Text: "⬅️ Назад", Data: "f:cd:" + parentTok},
		},
	}

	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) handleFilesCallback(ctx context.Context, userID int64, msgID int, data string) (string, error) {
	switch {
	case strings.HasPrefix(data, "f:cd:"):
		tok := strings.TrimPrefix(data, "f:cd:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела, откройте /files заново", nil
		}
		return "", b.showFilesDir(ctx, userID, msgID, rel)

	case strings.HasPrefix(data, "f:pg:"):
		rest := strings.TrimPrefix(data, "f:pg:")
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) != 2 {
			return "Некорректная страница", nil
		}
		rel, ok := b.resolvePathToken(parts[0])
		if !ok {
			return "Кнопка устарела, откройте /files заново", nil
		}
		page, _ := strconv.Atoi(parts[1])
		return "", b.showFilesDirPage(ctx, userID, msgID, rel, page)

	case strings.HasPrefix(data, "f:item:"):
		tok := strings.TrimPrefix(data, "f:item:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела, откройте /files заново", nil
		}
		return "", b.showFileActions(ctx, userID, msgID, rel)

	case strings.HasPrefix(data, "f:ren:"):
		tok := strings.TrimPrefix(data, "f:ren:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела", nil
		}
		b.setUserPrompt(userID, &userPromptState{
			Kind:    promptRenamePath,
			RelPath: rel,
		})
		return "Введите новое имя", b.messenger.SendText(ctx, userID,
			fmt.Sprintf("Отправьте новое имя (без пути) для:\n/media/%s\n\nДля отмены введите /files.", rel), nil)

	case strings.HasPrefix(data, "f:mv:"):
		tok := strings.TrimPrefix(data, "f:mv:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела", nil
		}
		b.setUserPrompt(userID, &userPromptState{
			Kind:    promptMovePath,
			RelPath: rel,
		})
		return "Введите новый путь", b.messenger.SendText(ctx, userID,
			fmt.Sprintf("Отправьте новый путь относительно /media для:\n/media/%s\n\nНапример: movies/Film (2026)/Film (2026).mp4", rel), nil)

	case strings.HasPrefix(data, "f:delask:"):
		tok := strings.TrimPrefix(data, "f:delask:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела", nil
		}
		rows := [][]InlineButton{{
			{Text: "✅ Да, удалить", Data: "f:del:" + tok},
			{Text: "↩️ Отмена", Data: "f:item:" + tok},
		}}
		return "", b.messenger.EditText(ctx, userID, msgID, fmt.Sprintf("⚠️ Точно удалить?\n/media/%s", rel), rows)

	case strings.HasPrefix(data, "f:del:"):
		tok := strings.TrimPrefix(data, "f:del:")
		rel, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела", nil
		}
		if err := b.opts.Library.Delete(rel); err != nil {
			return "", err
		}
		parent := path.Dir(cleanRelPath(rel))
		if parent == "" {
			parent = "."
		}
		return "Удалено", b.showFilesDir(ctx, userID, msgID, parent)

	default:
		return "Неизвестное действие", nil
	}
}

func (b *Bot) handlePromptInput(ctx context.Context, userID int64, prompt *userPromptState, text string) error {
	switch prompt.Kind {
	case promptRenamePath:
		cleanName := library.SanitizeName(text)
		if cleanName == "" {
			return b.messenger.SendText(ctx, userID, "Некорректное имя. Попробуйте /files.", nil)
		}
		parent := path.Dir(cleanRelPath(prompt.RelPath))
		dstRel := cleanName
		if parent != "." && parent != "" {
			dstRel = path.Join(parent, cleanName)
		}
		if err := b.opts.Library.Move(prompt.RelPath, dstRel); err != nil {
			return b.messenger.SendText(ctx, userID, "Ошибка переименования: "+err.Error(), nil)
		}
		return b.messenger.SendText(ctx, userID, fmt.Sprintf("✅ Переименовано в:\n/media/%s", dstRel), nil)

	case promptMovePath:
		dstRel := strings.TrimPrefix(strings.TrimSpace(text), "/media/")
		dstRel = strings.TrimPrefix(dstRel, "/")
		if err := b.opts.Library.Move(prompt.RelPath, dstRel); err != nil {
			return b.messenger.SendText(ctx, userID, "Ошибка перемещения: "+err.Error(), nil)
		}
		return b.messenger.SendText(ctx, userID, fmt.Sprintf("✅ Перемещено в:\n/media/%s", dstRel), nil)

	case promptNewSeries, promptNewMovie:
		return b.handleMediaTitlePrompt(ctx, userID, prompt, text)

	default:
		return nil
	}
}

func cleanRelPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || trimmed == "." {
		return "."
	}
	trimmed = strings.TrimPrefix(trimmed, "/")
	cleaned := path.Clean(trimmed)
	if cleaned == "" || cleaned == "/" {
		return "."
	}
	return cleaned
}

func isProtectedRelPath(rel string) bool {
	switch cleanRelPath(rel) {
	case ".", "movies", "series", "cartoons", "documentaries", "downloads", "downloads/processing", "downloads/completed":
		return true
	default:
		return false
	}
}

func truncateLabel(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}
