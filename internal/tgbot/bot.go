package tgbot

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/downloader"
	"github.com/kanef1/mediahub/internal/jellyfin"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/security"
	"github.com/kanef1/mediahub/internal/sources"
	"github.com/kanef1/mediahub/internal/storage/sqlite"
	"github.com/kanef1/mediahub/internal/sysmon"
)

// InlineButton описывает кнопку inline-клавиатуры в абстрактном виде (для удобного тестирования).
type InlineButton struct {
	Text string
	Data string
}

// Messenger абстрагирует отправку и редактирование сообщений Telegram.
type Messenger interface {
	SendText(ctx context.Context, userID int64, text string, rows [][]InlineButton) error
	EditText(ctx context.Context, userID int64, msgID int, text string, rows [][]InlineButton) error
	AnswerCallback(ctx context.Context, queryID int64, text string) error
}

// Options задаёт зависимости и параметры запуска Telegram MTProto-бота.
type Options struct {
	APIID            int
	APIHash          string
	BotToken         string
	ProxyURL         string
	SessionPath      string
	AllowedUserIDs   []int64
	MaxFileSizeBytes int64
	Logger           *slog.Logger

	Jail       *security.PathJail
	Library    *library.Manager
	Sysmon     *sysmon.Monitor
	Jellyfin   *jellyfin.Client
	Downloader *downloader.Manager
	Sources    *sources.Registry
	State      *sqlite.StateRepository
	Jobs       *sqlite.JobRepository
}

type inputPromptKind string

const (
	promptRenamePath inputPromptKind = "rename"
	promptMovePath   inputPromptKind = "move"
	promptNewSeries  inputPromptKind = "new_series"
	promptNewMovie   inputPromptKind = "new_movie"
)

type userPromptState struct {
	Kind      inputPromptKind
	RelPath   string
	Category  domain.Category
	PendingID string
}

type pendingClassification struct {
	ID       string
	RelPath  string
	OrigName string
	Caption  string
	Ext      string
	Spec     domain.MediaSpec
}

// Bot реализует Telegram-бота на базе gotd/td (MTProto) и обработчик Telegram-загрузок.
type Bot struct {
	opts      Options
	auth      *Authorizer
	logger    *slog.Logger
	messenger Messenger

	mu          sync.Mutex
	client      *telegram.Client
	api         *tg.Client
	accessHash  map[int64]int64
	pathTokens  map[string]string
	pending     map[string]*pendingClassification
	userPrompts map[int64]*userPromptState
	tokenSeq    atomic.Int64
}

// New создаёт экземпляр Bot.
func New(opts Options) (*Bot, error) {
	if opts.Jail == nil || opts.Library == nil || opts.Sysmon == nil || opts.Downloader == nil || opts.State == nil {
		return nil, fmt.Errorf("tgbot required dependencies must not be nil")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MaxFileSizeBytes <= 0 {
		opts.MaxFileSizeBytes = 4 * 1024 * 1024 * 1024
	}

	b := &Bot{
		opts:        opts,
		auth:        NewAuthorizer(opts.AllowedUserIDs),
		logger:      opts.Logger,
		accessHash:  make(map[int64]int64),
		pathTokens:  make(map[string]string),
		pending:     make(map[string]*pendingClassification),
		userPrompts: make(map[int64]*userPromptState),
	}
	b.messenger = &mtprotoMessenger{bot: b}
	return b, nil
}

// IsConfigured возвращает true, если заданы обязательные параметры для запуска MTProto-бота.
func (b *Bot) IsConfigured() bool {
	return b != nil && b.opts.APIID > 0 && strings.TrimSpace(b.opts.APIHash) != "" && strings.TrimSpace(b.opts.BotToken) != ""
}

// Run запускает MTProto-клиента gotd/td и блокируется до отмены ctx или фатальной ошибки.
func (b *Bot) Run(ctx context.Context) error {
	if !b.IsConfigured() {
		return domain.ErrNotConfigured
	}

	dispatcher := tg.NewUpdateDispatcher()
	dispatcher.OnNewMessage(func(hCtx context.Context, e tg.Entities, update *tg.UpdateNewMessage) error {
		msg, ok := update.Message.(*tg.Message)
		if !ok {
			return nil
		}
		b.rememberEntities(hCtx, e)
		return b.handleMessage(hCtx, msg)
	})
	dispatcher.OnBotCallbackQuery(func(hCtx context.Context, e tg.Entities, update *tg.UpdateBotCallbackQuery) error {
		b.rememberEntities(hCtx, e)
		return b.handleCallback(hCtx, update)
	})

	tgOpts := telegram.Options{
		UpdateHandler: dispatcher,
	}

	if strings.TrimSpace(b.opts.SessionPath) != "" {
		if err := os.MkdirAll(filepath.Dir(b.opts.SessionPath), 0o755); err != nil {
			return fmt.Errorf("create tg session dir: %w", err)
		}
		tgOpts.SessionStorage = &session.FileStorage{Path: b.opts.SessionPath}
	}

	if strings.TrimSpace(b.opts.ProxyURL) != "" {
		dialer, err := BuildProxyDialer(b.opts.ProxyURL)
		if err != nil {
			return err
		}
		tgOpts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: dialer})
		b.logger.Info("telegram proxy enabled")
	}

	client := telegram.NewClient(b.opts.APIID, b.opts.APIHash, tgOpts)
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()

	return client.Run(ctx, func(runCtx context.Context) error {
		status, err := client.Auth().Status(runCtx)
		if err != nil {
			return fmt.Errorf("check tg auth status: %w", err)
		}
		if !status.Authorized {
			if _, err := client.Auth().Bot(runCtx, b.opts.BotToken); err != nil {
				return fmt.Errorf("tg bot auth: %w", err)
			}
		}

		b.mu.Lock()
		b.api = client.API()
		b.mu.Unlock()

		b.logger.Info("telegram MTProto bot started")
		<-runCtx.Done()
		return nil
	})
}

// Download реализует downloader.Handler для потоковой загрузки файлов из Telegram до 4 GB.
func (b *Bot) Download(ctx context.Context, job domain.DownloadJob, dst io.Writer, onProgress downloader.ProgressFunc) (int64, error) {
	var ref tgSourceRef
	if err := json.Unmarshal([]byte(job.SourceRef), &ref); err != nil {
		return 0, fmt.Errorf("decode telegram source ref: %w", err)
	}

	b.mu.Lock()
	client := b.client
	b.mu.Unlock()
	if client == nil {
		return 0, fmt.Errorf("telegram client is not running")
	}

	fileRef, err := base64.StdEncoding.DecodeString(ref.FileReferenceB64)
	if err != nil {
		return 0, fmt.Errorf("decode file_reference: %w", err)
	}

	loc := &tg.InputDocumentFileLocation{
		ID:            ref.DocumentID,
		AccessHash:    ref.AccessHash,
		FileReference: fileRef,
		ThumbSize:     "",
	}

	builder := client.Download(loc)
	if ref.Size > 0 {
		builder = builder.WithSize(ref.Size)
	}
	if onProgress != nil {
		builder = builder.WithProgress(func(done, total int64) {
			onProgress(done, total)
		})
	}

	if _, err := builder.Stream(ctx, dst); err != nil {
		return 0, fmt.Errorf("stream telegram file: %w", err)
	}
	return ref.Size, nil
}

// NotifyJobCompleted вызывается после завершения задачи в downloader.Manager.
func (b *Bot) NotifyJobCompleted(ctx context.Context, job domain.DownloadJob) {
	switch job.SourceType {
	case domain.SourceTelegram:
		var ref tgSourceRef
		if err := json.Unmarshal([]byte(job.SourceRef), &ref); err != nil || ref.UserID == 0 {
			return
		}
		b.handleCompletedJobNotification(ctx, ref.UserID, ref.FileName, ref.Caption, ref.NeedsClassify, job)

	case domain.SourceURL:
		var ref sources.URLSourceRef
		if err := json.Unmarshal([]byte(job.SourceRef), &ref); err != nil || ref.UserID == 0 {
			return
		}
		b.handleCompletedJobNotification(ctx, ref.UserID, ref.FileName, ref.Title, ref.NeedsClassify, job)
	}
}

func (b *Bot) handleMessage(ctx context.Context, msg *tg.Message) error {
	userID, ok := b.auth.ExtractMessageUserID(msg)
	if !ok {
		return nil
	}

	if doc, filename, isVideo := extractVideoDocument(msg); doc != nil {
		if !isVideo {
			return b.messenger.SendText(ctx, userID, "Поддерживаются только видеофайлы (mp4, mkv, avi, mov, webm, m4v, ts).", nil)
		}
		return b.handleIncomingVideo(ctx, userID, msg.ID, doc, filename, msg.Message)
	}

	text := strings.TrimSpace(msg.Message)
	if text == "" {
		return nil
	}

	if strings.HasPrefix(text, "/") {
		// Новая команда сбрасывает ожидание текстового ввода.
		b.clearUserPrompt(userID)
		return b.dispatchCommand(ctx, userID, text)
	}

	if prompt := b.popUserPrompt(userID); prompt != nil {
		return b.handlePromptInput(ctx, userID, prompt, text)
	}

	if rawURL, hint, isURL := extractURLMessage(text); isURL {
		return b.handleIncomingURL(ctx, userID, msg.ID, rawURL, hint)
	}

	return b.messenger.SendText(ctx, userID, "Отправьте видеофайл, разрешённую ссылку или воспользуйтесь /help.", nil)
}

func (b *Bot) handleCallback(ctx context.Context, upd *tg.UpdateBotCallbackQuery) error {
	if upd == nil || !b.auth.IsAllowed(upd.UserID) {
		return nil
	}

	data := string(upd.Data)
	toast, err := b.dispatchCallback(ctx, upd.UserID, upd.MsgID, data)
	if err != nil {
		b.logger.Warn("callback handling failed", "user_id", upd.UserID, "data", data, "error", err)
		toast = "Ошибка: " + err.Error()
	}
	if len(toast) > 190 {
		toast = toast[:190] + "..."
	}
	_ = b.messenger.AnswerCallback(ctx, upd.QueryID, toast)
	return nil
}

func (b *Bot) rememberEntities(ctx context.Context, e tg.Entities) {
	for id, u := range e.Users {
		if u == nil || !b.auth.IsAllowed(id) {
			continue
		}
		b.mu.Lock()
		prev := b.accessHash[id]
		b.accessHash[id] = u.AccessHash
		b.mu.Unlock()

		if prev != u.AccessHash && u.AccessHash != 0 {
			_ = b.opts.State.Set(ctx, fmt.Sprintf("tg_access_hash:%d", id), strconv.FormatInt(u.AccessHash, 10))
		}
	}
}

func (b *Bot) getInputPeer(ctx context.Context, userID int64) (*tg.InputPeerUser, error) {
	b.mu.Lock()
	hash, ok := b.accessHash[userID]
	b.mu.Unlock()

	if !ok {
		if raw, found, err := b.opts.State.Get(ctx, fmt.Sprintf("tg_access_hash:%d", userID)); err == nil && found {
			if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
				hash = parsed
				ok = true
				b.mu.Lock()
				b.accessHash[userID] = parsed
				b.mu.Unlock()
			}
		}
	}

	if !ok {
		return &tg.InputPeerUser{UserID: userID}, nil
	}
	return &tg.InputPeerUser{UserID: userID, AccessHash: hash}, nil
}

func (b *Bot) savePathToken(relPath string) string {
	id := strconv.FormatInt(b.tokenSeq.Add(1), 36)
	b.mu.Lock()
	b.pathTokens[id] = relPath
	b.mu.Unlock()
	return id
}

func (b *Bot) resolvePathToken(token string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.pathTokens[token]
	return p, ok
}

func (b *Bot) setUserPrompt(userID int64, state *userPromptState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.userPrompts[userID] = state
}

func (b *Bot) popUserPrompt(userID int64) *userPromptState {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.userPrompts[userID]
	delete(b.userPrompts, userID)
	return st
}

func (b *Bot) clearUserPrompt(userID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.userPrompts, userID)
}

type mtprotoMessenger struct {
	bot *Bot
}

func (m *mtprotoMessenger) SendText(ctx context.Context, userID int64, text string, rows [][]InlineButton) error {
	m.bot.mu.Lock()
	api := m.bot.api
	m.bot.mu.Unlock()
	if api == nil {
		return fmt.Errorf("telegram api is not initialized")
	}

	peer, err := m.bot.getInputPeer(ctx, userID)
	if err != nil {
		return err
	}

	req := &tg.MessagesSendMessageRequest{
		Peer:      peer,
		Message:   text,
		RandomID:  cryptoRandomInt64(),
		NoWebpage: true,
	}
	if markup := toReplyMarkup(rows); markup != nil {
		req.SetReplyMarkup(markup)
	}

	_, err = api.MessagesSendMessage(ctx, req)
	return err
}

func (m *mtprotoMessenger) EditText(ctx context.Context, userID int64, msgID int, text string, rows [][]InlineButton) error {
	m.bot.mu.Lock()
	api := m.bot.api
	m.bot.mu.Unlock()
	if api == nil {
		return fmt.Errorf("telegram api is not initialized")
	}

	peer, err := m.bot.getInputPeer(ctx, userID)
	if err != nil {
		return err
	}

	req := &tg.MessagesEditMessageRequest{
		Peer:      peer,
		ID:        msgID,
		NoWebpage: true,
	}
	req.SetMessage(text)
	if markup := toReplyMarkup(rows); markup != nil {
		req.SetReplyMarkup(markup)
	}

	_, err = api.MessagesEditMessage(ctx, req)
	return err
}

func (m *mtprotoMessenger) AnswerCallback(ctx context.Context, queryID int64, text string) error {
	m.bot.mu.Lock()
	api := m.bot.api
	m.bot.mu.Unlock()
	if api == nil {
		return nil
	}

	req := &tg.MessagesSetBotCallbackAnswerRequest{
		QueryID: queryID,
	}
	if text != "" {
		req.SetMessage(text)
	}
	_, err := api.MessagesSetBotCallbackAnswer(ctx, req)
	return err
}

func toReplyMarkup(rows [][]InlineButton) tg.ReplyMarkupClass {
	if len(rows) == 0 {
		return nil
	}
	tgRows := make([]tg.KeyboardInlineButtonRow, 0, len(rows))
	for _, row := range rows {
		if len(row) == 0 {
			continue
		}
		btns := make([]tg.KeyboardInlineButton, 0, len(row))
		for _, btn := range row {
			btns = append(btns, tg.KeyboardInlineButton{
				Text: btn.Text,
				Type: &tg.InlineButtonTypeCallback{
					Data: []byte(btn.Data),
				},
			})
		}
		tgRows = append(tgRows, tg.KeyboardInlineButtonRow{Buttons: btns})
	}
	if len(tgRows) == 0 {
		return nil
	}
	return &tg.ReplyInlineMarkup{Rows: tgRows}
}

func cryptoRandomInt64() int64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 1
	}
	v := int64(binary.BigEndian.Uint64(buf[:]) & 0x7fffffffffffffff)
	if v == 0 {
		return 1
	}
	return v
}

func formatBytes(bytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bytes >= gb:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func formatUintBytes(bytes uint64) string {
	return formatBytes(int64(bytes))
}

func isErrText(err error) string {
	if errors.Is(err, domain.ErrNotConfigured) {
		return "не настроено (проверьте .env)"
	}
	return err.Error()
}
