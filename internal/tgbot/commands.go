package tgbot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/kanef1/mediahub/internal/domain"
)

func (b *Bot) dispatchCommand(ctx context.Context, userID int64, raw string) error {
	cmd := strings.Fields(raw)[0]
	if idx := strings.IndexByte(cmd, '@'); idx >= 0 {
		cmd = cmd[:idx]
	}
	cmd = strings.ToLower(cmd)

	switch cmd {
	case "/start", "/help":
		return b.cmdHelp(ctx, userID)
	case "/status":
		return b.cmdStatus(ctx, userID)
	case "/queue":
		return b.cmdQueue(ctx, userID, 0)
	case "/files":
		return b.showFilesDir(ctx, userID, 0, ".")
	case "/scan":
		return b.cmdScan(ctx, userID)
	case "/season":
		return b.cmdSeason(ctx, userID, 0)
	default:
		return b.messenger.SendText(ctx, userID, "Неизвестная команда. Используйте /help.", nil)
	}
}

func (b *Bot) dispatchCallback(ctx context.Context, userID int64, msgID int, data string) (string, error) {
	switch {
	case data == "q:refresh":
		return "Обновлено", b.cmdQueue(ctx, userID, msgID)
	case strings.HasPrefix(data, "q:cancel:"):
		idStr := strings.TrimPrefix(data, "q:cancel:")
		jobID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || jobID <= 0 {
			return "", fmt.Errorf("некорректный ID задачи")
		}
		if err := b.opts.Downloader.Cancel(ctx, jobID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Задача #%d отменена", jobID), b.cmdQueue(ctx, userID, msgID)

	case strings.HasPrefix(data, "f:"):
		return b.handleFilesCallback(ctx, userID, msgID, data)

	case strings.HasPrefix(data, "m:"):
		return b.handleMediaCallback(ctx, userID, msgID, data)

	case strings.HasPrefix(data, "s:"):
		return b.handleSeasonCallback(ctx, userID, msgID, data)

	default:
		return "Неизвестное действие", nil
	}
}

func (b *Bot) cmdHelp(ctx context.Context, userID int64) error {
	msg := strings.Join([]string{
		"MediaHub — управление медиатекой",
		"",
		"Команды:",
		"/status — нагрузка сервера, место на диске, Jellyfin и очередь",
		"/queue — активные загрузки и история (с отменой задач)",
		"/files — обзор, переименование, перемещение и удаление файлов",
		"/scan — запустить сканирование библиотек Jellyfin",
		"/season — настройка или отключение режима заливки сезона",
		"",
		"Просто отправьте видеофайл или разрешённую ссылку (прямой URL, Internet Archive, Wikimedia Commons, Blender Open Movies).",
	}, "\n")
	return b.messenger.SendText(ctx, userID, msg, nil)
}

func (b *Bot) cmdStatus(ctx context.Context, userID int64) error {
	snap, err := b.opts.Sysmon.Snapshot(ctx)
	if err != nil {
		return b.messenger.SendText(ctx, userID, "Ошибка сбора метрик: "+err.Error(), nil)
	}

	var cpuLine string
	if snap.CPU.Supported {
		cpuLine = fmt.Sprintf("CPU: %.1f%% (load: %.2f, %.2f, %.2f)", snap.CPU.UsagePercent, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15)
	} else {
		cpuLine = "CPU: n/a (non-Linux)"
	}

	var ramLine string
	if snap.Memory.Supported {
		ramLine = fmt.Sprintf("RAM: %s / %s (%.1f%%)", formatUintBytes(snap.Memory.UsedBytes), formatUintBytes(snap.Memory.TotalBytes), snap.Memory.UsedPercent)
	} else {
		ramLine = "RAM: n/a (non-Linux)"
	}

	diskLine := fmt.Sprintf("Диск (%s): свободно %s из %s",
		snap.Disk.Path,
		formatUintBytes(snap.Disk.AvailableBytes),
		formatUintBytes(snap.Disk.TotalBytes),
	)

	jfLine := "Jellyfin: не настроен"
	if b.opts.Jellyfin != nil {
		if info, err := b.opts.Jellyfin.Ping(ctx); err != nil {
			jfLine = "Jellyfin: недоступен (" + isErrText(err) + ")"
		} else {
			jfLine = fmt.Sprintf("Jellyfin: OK (%s v%s)", info.ServerName, info.Version)
		}
	}

	active, err := b.opts.Downloader.ListActive(ctx)
	queueLine := "Очередь: ошибка чтения"
	if err == nil {
		queueLine = fmt.Sprintf("Очередь: %d активных/ожидающих задач", len(active))
	}

	seasonLine := "Режим заливки сезона: выключен"
	if st, ok := b.getSeasonMode(ctx, userID); ok && st.Enabled {
		seasonLine = fmt.Sprintf("Режим заливки сезона: %s (Season %02d, след. E%02d)", st.ShowDir, st.Season, st.NextEpisode)
	}

	text := strings.Join([]string{
		"Состояние MediaHub:",
		cpuLine,
		ramLine,
		diskLine,
		jfLine,
		queueLine,
		seasonLine,
	}, "\n")
	return b.messenger.SendText(ctx, userID, text, nil)
}

func (b *Bot) cmdQueue(ctx context.Context, userID int64, editMsgID int) error {
	active, err := b.opts.Downloader.ListActive(ctx)
	if err != nil {
		return err
	}
	recent, err := b.opts.Downloader.ListRecent(ctx, 8)
	if err != nil {
		return err
	}

	var lines []string
	var rows [][]InlineButton

	lines = append(lines, "Активные загрузки:")
	if len(active) == 0 {
		lines = append(lines, "— нет активных задач")
	} else {
		for _, job := range active {
			name := job.Title
			if name == "" {
				name = job.TargetPath
			}
			if name == "" {
				name = fmt.Sprintf("Задача #%d", job.ID)
			}

			progress := formatBytes(job.DownloadedBytes)
			if job.TotalBytes > 0 {
				pct := float64(job.DownloadedBytes) / float64(job.TotalBytes) * 100
				progress = fmt.Sprintf("%s / %s (%.0f%%)", formatBytes(job.DownloadedBytes), formatBytes(job.TotalBytes), pct)
			}
			lines = append(lines, fmt.Sprintf("#%d [%s] %s — %s", job.ID, job.Status, name, progress))
			rows = append(rows, []InlineButton{{
				Text: fmt.Sprintf("❌ Отменить #%d", job.ID),
				Data: fmt.Sprintf("q:cancel:%d", job.ID),
			}})
		}
	}

	var history []string
	for _, job := range recent {
		if job.Status == domain.JobStatusQueued || job.Status == domain.JobStatusDownloading {
			continue
		}
		name := job.Title
		if name == "" {
			name = job.TargetPath
		}
		if name == "" {
			name = fmt.Sprintf("#%d", job.ID)
		}
		entry := fmt.Sprintf("#%d [%s] %s", job.ID, job.Status, name)
		if job.ErrorMessage != "" {
			entry += " — " + job.ErrorMessage
		}
		history = append(history, entry)
		if len(history) >= 5 {
			break
		}
	}

	if len(history) > 0 {
		lines = append(lines, "", "Последние завершённые:")
		lines = append(lines, history...)
	}

	rows = append(rows, []InlineButton{{Text: "🔄 Обновить", Data: "q:refresh"}})
	text := strings.Join(lines, "\n")

	if editMsgID > 0 {
		return b.messenger.EditText(ctx, userID, editMsgID, text, rows)
	}
	return b.messenger.SendText(ctx, userID, text, rows)
}

func (b *Bot) cmdScan(ctx context.Context, userID int64) error {
	if b.opts.Jellyfin == nil || !b.opts.Jellyfin.IsConfigured() {
		return b.messenger.SendText(ctx, userID, "Jellyfin API не настроен (укажите JELLYFIN_URL и JELLYFIN_API_KEY).", nil)
	}
	if err := b.opts.Jellyfin.RefreshAll(ctx); err != nil {
		return b.messenger.SendText(ctx, userID, "Ошибка обновления Jellyfin: "+err.Error(), nil)
	}
	return b.messenger.SendText(ctx, userID, "Сканирование библиотек Jellyfin запущено.", nil)
}
