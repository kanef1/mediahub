package tgbot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/downloader"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/metadata"
	"github.com/kanef1/mediahub/internal/sources"
)

type tgSourceRef struct {
	UserID           int64  `json:"user_id"`
	MessageID        int    `json:"message_id"`
	DocumentID       int64  `json:"document_id"`
	AccessHash       int64  `json:"access_hash"`
	FileReferenceB64 string `json:"file_reference_b64"`
	DCID             int    `json:"dc_id"`
	Size             int64  `json:"size"`
	FileName         string `json:"file_name"`
	MimeType         string `json:"mime_type"`
	Caption          string `json:"caption"`
	NeedsClassify    bool   `json:"needs_classify"`
}

// SeasonModeState хранит настройки «режима заливки сезона» для пользователя в SQLite.
type SeasonModeState struct {
	Enabled     bool   `json:"enabled"`
	ShowDir     string `json:"show_dir"`
	ShowTitle   string `json:"show_title"`
	Year        int    `json:"year,omitempty"`
	Season      int    `json:"season"`
	NextEpisode int    `json:"next_episode"`
}

var (
	reShowDirYear   = regexp.MustCompile(`^(.+?)\s*\(((?:19|20)\d{2})\)$`)
	reEpisodeMarker = regexp.MustCompile(`(?i)s\d{1,2}e(\d{1,3})`)
)

func extractVideoDocument(msg *tg.Message) (doc *tg.Document, filename string, isVideo bool) {
	if msg == nil || msg.Media == nil {
		return nil, "", false
	}
	mediaDoc, ok := msg.Media.(*tg.MessageMediaDocument)
	if !ok {
		return nil, "", false
	}
	if mediaDoc.Round || mediaDoc.Voice {
		return nil, "", false
	}

	d, ok := mediaDoc.Document.(*tg.Document)
	if !ok || d == nil {
		return nil, "", false
	}

	var hasVideoAttr bool
	for _, attr := range d.Attributes {
		switch a := attr.(type) {
		case *tg.DocumentAttributeFilename:
			filename = strings.TrimSpace(a.FileName)
		case *tg.DocumentAttributeVideo:
			if !a.RoundMessage {
				hasVideoAttr = true
			}
		}
	}

	ext := strings.ToLower(filepath.Ext(filename))
	isVideoExt := isSupportedVideoExt(ext)
	isVideoMime := strings.HasPrefix(strings.ToLower(d.MimeType), "video/")

	if !mediaDoc.Video && !hasVideoAttr && !isVideoMime && !isVideoExt {
		return d, filename, false
	}

	if filename == "" {
		filename = fmt.Sprintf("tg_%d%s", d.ID, extFromMime(d.MimeType))
	} else if !isVideoExt {
		filename += extFromMime(d.MimeType)
	}
	return d, filename, true
}

func (b *Bot) handleIncomingVideo(ctx context.Context, userID int64, msgID int, doc *tg.Document, filename, caption string) error {
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = extFromMime(doc.MimeType)
	}

	category, title, targetPath, needsClassify := b.planMediaTarget(ctx, userID, msgID, doc.ID, filename, caption, ext)

	ref := tgSourceRef{
		UserID:           userID,
		MessageID:        msgID,
		DocumentID:       doc.ID,
		AccessHash:       doc.AccessHash,
		FileReferenceB64: base64.StdEncoding.EncodeToString(doc.FileReference),
		DCID:             doc.DCID,
		Size:             doc.Size,
		FileName:         filename,
		MimeType:         doc.MimeType,
		Caption:          strings.TrimSpace(caption),
		NeedsClassify:    needsClassify,
	}

	rawRef, err := json.Marshal(ref)
	if err != nil {
		return err
	}

	job, err := b.opts.Downloader.Enqueue(ctx, downloader.EnqueueRequest{
		SourceType:    domain.SourceTelegram,
		SourceRef:     string(rawRef),
		Category:      category,
		Title:         title,
		TargetPath:    targetPath,
		ExpectedBytes: doc.Size,
	})
	if err != nil {
		return b.messenger.SendText(ctx, userID, "❌ Не удалось добавить в очередь: "+err.Error(), nil)
	}

	statusNote := "Файл будет проанализирован (включая MP4-тег) после загрузки."
	if !needsClassify {
		statusNote = "Целевой путь: /media/" + targetPath
	}

	return b.messenger.SendText(ctx, userID, fmt.Sprintf(
		"⏳ Задача #%d добавлена в очередь (%s).\n%s",
		job.ID, formatBytes(doc.Size), statusNote,
	), nil)
}

func (b *Bot) handleIncomingURL(ctx context.Context, userID int64, msgID int, rawURL, hint string) error {
	if b.opts.Sources == nil {
		return b.messenger.SendText(ctx, userID, "Загрузка по URL не настроена.", nil)
	}

	resolved, err := b.opts.Sources.Resolve(ctx, rawURL)
	if err != nil {
		return b.messenger.SendText(ctx, userID, "❌ Ссылка отклонена: "+err.Error(), nil)
	}

	caption := strings.TrimSpace(hint)
	if caption == "" {
		caption = resolved.Title
	}

	ext := strings.ToLower(filepath.Ext(resolved.FileName))
	if ext == "" {
		ext = extFromMime(resolved.ContentType)
	}

	category, title, targetPath, needsClassify := b.planMediaTarget(ctx, userID, msgID, 0, resolved.FileName, caption, ext)

	ref := sources.URLSourceRef{
		UserID:        userID,
		URL:           resolved.DownloadURL,
		OriginalURL:   rawURL,
		Provider:      resolved.Provider,
		FileName:      resolved.FileName,
		Title:         caption,
		NeedsClassify: needsClassify,
	}
	rawRef, err := json.Marshal(ref)
	if err != nil {
		return err
	}

	job, err := b.opts.Downloader.Enqueue(ctx, downloader.EnqueueRequest{
		SourceType:    domain.SourceURL,
		SourceRef:     string(rawRef),
		Category:      category,
		Title:         title,
		TargetPath:    targetPath,
		ExpectedBytes: resolved.SizeBytes,
	})
	if err != nil {
		return b.messenger.SendText(ctx, userID, "❌ Не удалось добавить URL в очередь: "+err.Error(), nil)
	}

	sizeInfo := "размер уточняется"
	if resolved.SizeBytes > 0 {
		sizeInfo = formatBytes(resolved.SizeBytes)
	}
	statusNote := "Файл будет проанализирован (включая MP4-тег) после загрузки."
	if !needsClassify {
		statusNote = "Целевой путь: /media/" + targetPath
	}

	return b.messenger.SendText(ctx, userID, fmt.Sprintf(
		"⏳ URL-задача #%d [%s] добавлена в очередь (%s).\n%s",
		job.ID, resolved.Provider, sizeInfo, statusNote,
	), nil)
}

func (b *Bot) planMediaTarget(ctx context.Context, userID int64, msgID int, docID int64, filename, caption, ext string) (category domain.Category, title, targetPath string, needsClassify bool) {
	parsed := metadata.ParseChain(filename, caption, nil)
	if parsed.Recognized {
		spec := parsed.Spec
		if spec.Ext == "" {
			spec.Ext = ext
		}
		if rel, err := library.BuildRelativePath(spec); err == nil {
			return spec.Category, spec.Title, filepath.ToSlash(rel), false
		}
	}

	if st, ok := b.getSeasonMode(ctx, userID); ok && st.Enabled && st.Season >= 1 && st.NextEpisode >= 1 {
		spec := domain.MediaSpec{
			Category: domain.CategorySeries,
			Title:    st.ShowTitle,
			Year:     st.Year,
			Season:   st.Season,
			Episode:  st.NextEpisode,
			Ext:      ext,
		}
		if rel, err := library.BuildRelativePath(spec); err == nil {
			st.NextEpisode++
			_ = b.saveSeasonMode(ctx, userID, st)
			return domain.CategorySeries, fmt.Sprintf("%s S%02dE%02d", st.ShowTitle, st.Season, st.NextEpisode-1), filepath.ToSlash(rel), false
		}
	}

	safeName := library.SanitizeName(strings.TrimSuffix(filename, filepath.Ext(filename)))
	if safeName == "" {
		safeName = fmt.Sprintf("video_%d_%d", msgID, docID)
	}
	target := filepath.ToSlash(filepath.Join("downloads", "completed", fmt.Sprintf("pending_%d_%s%s", msgID, safeName, ext)))
	return "", safeName + ext, target, true
}

func (b *Bot) handleCompletedJobNotification(ctx context.Context, userID int64, origFileName, caption string, needsClassify bool, job domain.DownloadJob) {
	if !needsClassify {
		_ = b.messenger.SendText(ctx, userID, fmt.Sprintf(
			"✅ Загружено и сохранено:\n/media/%s",
			job.TargetPath,
		), nil)
		return
	}

	// Читаем MP4-тег ©nam из уже скачанного файла без чтения всего файла в память.
	ext := strings.ToLower(filepath.Ext(job.TargetPath))
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(origFileName))
	}

	var parsed metadata.ParseResult
	if absPath, err := b.opts.Jail.SafePath(job.TargetPath); err == nil {
		if f, openErr := os.Open(absPath); openErr == nil {
			parsed = metadata.ParseChain(origFileName, caption, f)
			_ = f.Close()
		}
	}

	pid := strconv.FormatInt(b.tokenSeq.Add(1), 36)
	p := &pendingClassification{
		ID:       pid,
		RelPath:  job.TargetPath,
		OrigName: origFileName,
		Caption:  caption,
		Ext:      ext,
		Spec:     parsed.Spec,
	}
	if p.Spec.Ext == "" {
		p.Spec.Ext = ext
	}

	b.mu.Lock()
	b.pending[pid] = p
	b.mu.Unlock()

	if parsed.Recognized {
		if rel, err := library.BuildRelativePath(p.Spec); err == nil {
			text := fmt.Sprintf(
				"🎬 Файл скачан (%s).\nРаспознано (%s): %s\n\nСохранить в:\n/media/%s",
				formatBytes(job.TotalBytes),
				parsed.Source,
				p.Spec.Title,
				filepath.ToSlash(rel),
			)
			rows := [][]InlineButton{
				{{Text: "✅ Сохранить в 1 клик", Data: "m:ok:" + pid}},
				{
					{Text: "📂 Выбрать категорию", Data: "m:cats:" + pid},
					{Text: "🗑 Удалить", Data: "m:del:" + pid},
				},
			}
			_ = b.messenger.SendText(ctx, userID, text, rows)
			return
		}
	}

	_ = b.showCategoryPicker(ctx, userID, 0, p)
}

func extractURLMessage(text string) (rawURL, hint string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return "", "", false
	}
	first := fields[0]
	lower := strings.ToLower(first)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", "", false
	}
	hint = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), first))
	return first, hint, true
}

func (b *Bot) showCategoryPicker(ctx context.Context, userID int64, editMsgID int, p *pendingClassification) error {
	text := fmt.Sprintf("🎬 Файл скачан: %s\nНе удалось точно распознать название. Выберите категорию:", p.OrigName)
	rows := [][]InlineButton{
		{
			{Text: "🎬 Фильмы", Data: fmt.Sprintf("m:cat:%s:movies", p.ID)},
			{Text: "📺 Сериалы", Data: fmt.Sprintf("m:cat:%s:series", p.ID)},
		},
		{
			{Text: "🧸 Мультфильмы", Data: fmt.Sprintf("m:cat:%s:cartoons", p.ID)},
			{Text: "📚 Документалки", Data: fmt.Sprintf("m:cat:%s:documentaries", p.ID)},
		},
		{
			{Text: "🗑 Удалить файл", Data: "m:del:" + p.ID},
		},
	}
	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) handleMediaCallback(ctx context.Context, userID int64, msgID int, data string) (string, error) {
	parts := strings.Split(data, ":")
	if len(parts) < 3 {
		return "Некорректная кнопка", nil
	}
	action := parts[1]
	pid := parts[2]

	p := b.getPending(pid)
	if p == nil {
		return "Сессия выбора устарела, найдите файл в /files", nil
	}

	switch action {
	case "ok":
		return b.promotePending(ctx, userID, msgID, p, p.Spec, false)

	case "cats":
		return "", b.showCategoryPicker(ctx, userID, msgID, p)

	case "del":
		if err := b.opts.Library.Delete(p.RelPath); err != nil {
			return "", err
		}
		b.deletePending(pid)
		return "Удалено", b.messenger.EditText(ctx, userID, msgID, "🗑 Временный файл удалён.", nil)

	case "cat":
		if len(parts) < 4 {
			return "Не указана категория", nil
		}
		cat, err := domain.ParseCategory(parts[3])
		if err != nil {
			return "", err
		}
		if cat == domain.CategorySeries {
			return "", b.showSeriesPicker(ctx, userID, msgID, p)
		}
		b.setUserPrompt(userID, &userPromptState{
			Kind:      promptNewMovie,
			Category:  cat,
			PendingID: p.ID,
		})
		return "Введите название", b.messenger.SendText(ctx, userID,
			fmt.Sprintf("Введите название и при желании год для категории %s (например: Dune Part Two 2024):", cat), nil)

	case "sh":
		if len(parts) < 4 {
			return "Не выбран сериал", nil
		}
		showDir, ok := b.resolvePathToken(parts[3])
		if !ok {
			return "Кнопка устарела", nil
		}
		return "", b.showSeasonNumberPicker(ctx, userID, msgID, p.ID, showDir)

	case "new":
		b.setUserPrompt(userID, &userPromptState{
			Kind:      promptNewSeries,
			Category:  domain.CategorySeries,
			PendingID: p.ID,
		})
		return "Введите название сериала", b.messenger.SendText(ctx, userID,
			"Введите название сериала (при желании с годом, например: Ayda 2026):", nil)

	case "se":
		if len(parts) < 5 {
			return "Не выбран сезон", nil
		}
		showDir, ok := b.resolvePathToken(parts[3])
		if !ok {
			return "Кнопка устарела", nil
		}
		season, err := strconv.Atoi(parts[4])
		if err != nil || season < 1 {
			return "Некорректный номер сезона", nil
		}
		showTitle, year := splitShowDirTitleYear(showDir)
		nextEp := b.detectNextEpisode(showDir, season)

		spec := domain.MediaSpec{
			Category: domain.CategorySeries,
			Title:    showTitle,
			Year:     year,
			Season:   season,
			Episode:  nextEp,
			Ext:      p.Ext,
		}
		return b.promotePending(ctx, userID, msgID, p, spec, true)

	default:
		return "Неизвестное действие", nil
	}
}

func (b *Bot) showSeriesPicker(ctx context.Context, userID int64, editMsgID int, p *pendingClassification) error {
	dirs, err := b.opts.Library.ListSeries()
	if err != nil {
		return err
	}

	var rows [][]InlineButton
	for _, d := range dirs {
		tok := b.savePathToken(d.Name)
		rows = append(rows, []InlineButton{{
			Text: "📺 " + truncateLabel(d.Name, 36),
			Data: fmt.Sprintf("m:sh:%s:%s", p.ID, tok),
		}})
	}
	rows = append(rows, []InlineButton{
		{Text: "➕ Новый сериал", Data: "m:new:" + p.ID},
		{Text: "⬅️ Назад", Data: "m:cats:" + p.ID},
	})

	text := "Выберите существующий сериал или создайте новый:"
	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) showSeasonNumberPicker(ctx context.Context, userID int64, editMsgID int, pid, showDir string) error {
	tok := b.savePathToken(showDir)
	var rows [][]InlineButton
	row1 := make([]InlineButton, 0, 3)
	row2 := make([]InlineButton, 0, 3)
	for s := 1; s <= 6; s++ {
		btn := InlineButton{
			Text: fmt.Sprintf("Season %02d", s),
			Data: fmt.Sprintf("m:se:%s:%s:%d", pid, tok, s),
		}
		if s <= 3 {
			row1 = append(row1, btn)
		} else {
			row2 = append(row2, btn)
		}
	}
	rows = append(rows, row1, row2, []InlineButton{
		{Text: "⬅️ К сериалам", Data: fmt.Sprintf("m:cat:%s:series", pid)},
	})

	text := fmt.Sprintf("Сериал: %s\nВыберите сезон (номер серии определится автоматически):", showDir)
	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) handleMediaTitlePrompt(ctx context.Context, userID int64, prompt *userPromptState, text string) error {
	p := b.getPending(prompt.PendingID)
	if p == nil {
		return b.messenger.SendText(ctx, userID, "Сессия выбора устарела, используйте /files.", nil)
	}

	parsed := metadata.ParseText(text)
	title := parsed.Spec.Title
	if title == "" {
		title = library.SanitizeName(text)
	}
	if title == "" {
		return b.messenger.SendText(ctx, userID, "Некорректное название.", nil)
	}

	if prompt.Kind == promptNewSeries {
		showDir := title
		if parsed.Spec.Year > 0 {
			showDir = fmt.Sprintf("%s (%d)", title, parsed.Spec.Year)
		}
		return b.showSeasonNumberPicker(ctx, userID, 0, p.ID, showDir)
	}

	spec := domain.MediaSpec{
		Category: prompt.Category,
		Title:    title,
		Year:     parsed.Spec.Year,
		Ext:      p.Ext,
	}
	_, err := b.promotePending(ctx, userID, 0, p, spec, false)
	return err
}

func (b *Bot) promotePending(ctx context.Context, userID int64, editMsgID int, p *pendingClassification, spec domain.MediaSpec, offerSeasonMode bool) (string, error) {
	_, relPath, err := b.opts.Library.PromoteToLibrary(p.RelPath, spec)
	if err != nil {
		return "", err
	}
	b.deletePending(p.ID)

	if b.opts.Jellyfin != nil && b.opts.Jellyfin.IsConfigured() {
		_ = b.opts.Jellyfin.RefreshCategory(ctx, spec.Category)
	}

	msg := fmt.Sprintf("✅ Сохранено в библиотеку:\n/media/%s", relPath)
	var rows [][]InlineButton
	if offerSeasonMode && spec.Category == domain.CategorySeries {
		showDir := spec.Title
		if spec.Year > 0 {
			showDir = fmt.Sprintf("%s (%d)", spec.Title, spec.Year)
		}
		tok := b.savePathToken(showDir)
		rows = append(rows, []InlineButton{{
			Text: fmt.Sprintf("🔁 Включить заливку %s S%02d (далее E%02d)", truncateLabel(spec.Title, 18), spec.Season, spec.Episode+1),
			Data: fmt.Sprintf("s:on:%s:%d:%d", tok, spec.Season, spec.Episode+1),
		}})
	}

	if editMsgID > 0 {
		return "Сохранено", b.messenger.EditText(ctx, userID, editMsgID, msg, rows)
	}
	return "Сохранено", b.messenger.SendText(ctx, userID, msg, rows)
}

func (b *Bot) cmdSeason(ctx context.Context, userID int64, editMsgID int) error {
	st, ok := b.getSeasonMode(ctx, userID)
	var text string
	var rows [][]InlineButton

	if ok && st.Enabled {
		text = fmt.Sprintf(
			"🔁 Режим заливки сезона активен:\nСериал: %s\nСезон: %02d\nСледующая серия: E%02d",
			st.ShowDir, st.Season, st.NextEpisode,
		)
		rows = [][]InlineButton{{
			{Text: "⏹ Выключить режим сезона", Data: "s:off"},
		}}
	} else {
		text = "Режим заливки сезона выключен.\n\nЧтобы включить, отправьте серию без названия в имени, выберите сериал/сезон и нажмите кнопку режима заливки — либо выберите сериал ниже:"
		dirs, err := b.opts.Library.ListSeries()
		if err == nil {
			for _, d := range dirs {
				tok := b.savePathToken(d.Name)
				rows = append(rows, []InlineButton{{
					Text: "📺 " + truncateLabel(d.Name, 36),
					Data: "s:pick:" + tok,
				}})
			}
		}
	}

	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) handleSeasonCallback(ctx context.Context, userID int64, msgID int, data string) (string, error) {
	switch {
	case data == "s:off":
		_ = b.opts.State.Delete(ctx, seasonStateKey(userID))
		return "Режим заливки сезона выключен", b.cmdSeason(ctx, userID, msgID)

	case strings.HasPrefix(data, "s:pick:"):
		tok := strings.TrimPrefix(data, "s:pick:")
		showDir, ok := b.resolvePathToken(tok)
		if !ok {
			return "Кнопка устарела, откройте /season", nil
		}
		var rows [][]InlineButton
		row1 := make([]InlineButton, 0, 3)
		for s := 1; s <= 3; s++ {
			nextEp := b.detectNextEpisode(showDir, s)
			row1 = append(row1, InlineButton{
				Text: fmt.Sprintf("S%02d (с E%02d)", s, nextEp),
				Data: fmt.Sprintf("s:on:%s:%d:%d", tok, s, nextEp),
			})
		}
		rows = append(rows, row1, []InlineButton{{Text: "⬅️ Назад", Data: "s:menu"}})
		return "", b.messenger.EditText(ctx, userID, msgID, fmt.Sprintf("Выберите сезон для %s:", showDir), rows)

	case data == "s:menu":
		return "", b.cmdSeason(ctx, userID, msgID)

	case strings.HasPrefix(data, "s:on:"):
		rest := strings.TrimPrefix(data, "s:on:")
		parts := strings.Split(rest, ":")
		if len(parts) != 3 {
			return "Некорректные параметры сезона", nil
		}
		showDir, ok := b.resolvePathToken(parts[0])
		if !ok {
			return "Кнопка устарела", nil
		}
		season, err1 := strconv.Atoi(parts[1])
		nextEp, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || season < 1 || nextEp < 1 {
			return "Некорректный сезон/серия", nil
		}
		title, year := splitShowDirTitleYear(showDir)
		st := SeasonModeState{
			Enabled:     true,
			ShowDir:     showDir,
			ShowTitle:   title,
			Year:        year,
			Season:      season,
			NextEpisode: nextEp,
		}
		if err := b.saveSeasonMode(ctx, userID, st); err != nil {
			return "", err
		}
		return "Режим сезона включён", b.cmdSeason(ctx, userID, msgID)

	default:
		return "Неизвестное действие", nil
	}
}

func (b *Bot) detectNextEpisode(showDir string, season int) int {
	seasonRel := filepath.Join(string(domain.CategorySeries), showDir, fmt.Sprintf("Season %02d", season))
	entries, err := b.opts.Library.List(seasonRel)
	if err != nil {
		return 1
	}
	maxEp := 0
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		if m := reEpisodeMarker.FindStringSubmatch(e.Name); len(m) == 2 {
			if ep, err := strconv.Atoi(m[1]); err == nil && ep > maxEp {
				maxEp = ep
			}
		}
	}
	return maxEp + 1
}

func (b *Bot) getPending(id string) *pendingClassification {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pending[id]
}

func (b *Bot) deletePending(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pending, id)
}

func (b *Bot) getSeasonMode(ctx context.Context, userID int64) (SeasonModeState, bool) {
	raw, ok, err := b.opts.State.Get(ctx, seasonStateKey(userID))
	if err != nil || !ok {
		return SeasonModeState{}, false
	}
	var st SeasonModeState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return SeasonModeState{}, false
	}
	return st, true
}

func (b *Bot) saveSeasonMode(ctx context.Context, userID int64, st SeasonModeState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return b.opts.State.Set(ctx, seasonStateKey(userID), string(raw))
}

func seasonStateKey(userID int64) string {
	return fmt.Sprintf("season_mode:%d", userID)
}

func splitShowDirTitleYear(showDir string) (string, int) {
	trimmed := strings.TrimSpace(showDir)
	if m := reShowDirYear.FindStringSubmatch(trimmed); len(m) == 3 {
		y, _ := strconv.Atoi(m[2])
		return strings.TrimSpace(m[1]), y
	}
	return trimmed, 0
}

func isSupportedVideoExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".mp4", ".mkv", ".avi", ".mov", ".webm", ".m4v", ".ts":
		return true
	default:
		return false
	}
}

func extFromMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "video/x-matroska":
		return ".mkv"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "video/x-msvideo":
		return ".avi"
	default:
		return ".mp4"
	}
}
