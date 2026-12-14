package tgbot

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/downloader"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/security"
	"github.com/kanef1/mediahub/internal/sources"
	"github.com/kanef1/mediahub/internal/storage/sqlite"
	"github.com/kanef1/mediahub/internal/sysmon"
)

type recordedMsg struct {
	UserID int64
	MsgID  int
	Text   string
	Rows   [][]InlineButton
	Edited bool
}

type mockMessenger struct {
	mu   sync.Mutex
	msgs []recordedMsg
}

func (m *mockMessenger) SendText(_ context.Context, userID int64, text string, rows [][]InlineButton) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = append(m.msgs, recordedMsg{UserID: userID, Text: text, Rows: rows})
	return nil
}

func (m *mockMessenger) EditText(_ context.Context, userID int64, msgID int, text string, rows [][]InlineButton) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = append(m.msgs, recordedMsg{UserID: userID, MsgID: msgID, Text: text, Rows: rows, Edited: true})
	return nil
}

func (m *mockMessenger) AnswerCallback(_ context.Context, _ int64, _ string) error {
	return nil
}

func (m *mockMessenger) last() recordedMsg {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.msgs) == 0 {
		return recordedMsg{}
	}
	return m.msgs[len(m.msgs)-1]
}

func newTestBot(t *testing.T) (*Bot, *mockMessenger, *sqlite.JobRepository, string) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()

	mediaRoot := filepath.Join(tmp, "media")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	jail, err := security.NewPathJail(mediaRoot)
	if err != nil {
		t.Fatalf("NewPathJail: %v", err)
	}
	lib, err := library.NewManager(jail)
	if err != nil {
		t.Fatalf("library.NewManager: %v", err)
	}
	if err := lib.EnsureBaseDirs(); err != nil {
		t.Fatalf("EnsureBaseDirs: %v", err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(tmp, "bot.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	jobs, err := sqlite.NewJobRepository(db)
	if err != nil {
		t.Fatalf("NewJobRepository: %v", err)
	}
	state, err := sqlite.NewStateRepository(db)
	if err != nil {
		t.Fatalf("NewStateRepository: %v", err)
	}
	mon := sysmon.NewMonitor(jail.Root(), 0)
	dl, err := downloader.NewManager(jobs, jail, lib, mon, downloader.Options{
		Workers:          1,
		MaxFileSizeBytes: 100 * 1024 * 1024,
		PollInterval:     50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("downloader.NewManager: %v", err)
	}

	bot, err := New(Options{
		AllowedUserIDs:   []int64{42},
		MaxFileSizeBytes: 100 * 1024 * 1024,
		Jail:             jail,
		Library:          lib,
		Sysmon:           mon,
		Downloader:       dl,
		State:            state,
		Jobs:             jobs,
	})
	if err != nil {
		t.Fatalf("tgbot.New: %v", err)
	}
	mock := &mockMessenger{}
	bot.messenger = mock
	return bot, mock, jobs, jail.Root()
}

func buildBox(typ string, payload []byte) []byte {
	buf := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(buf[0:4], uint32(len(buf)))
	copy(buf[4:8], typ)
	copy(buf[8:], payload)
	return buf
}

func buildMP4Fixture(title string) []byte {
	dataPayload := append(make([]byte, 8), []byte(title)...)
	dataPayload[3] = 1
	namBox := buildBox("\xa9nam", buildBox("data", dataPayload))
	ilstBox := buildBox("ilst", namBox)
	metaBox := buildBox("meta", append(make([]byte, 4), ilstBox...))
	moovBox := buildBox("moov", buildBox("udta", metaBox))
	ftypBox := buildBox("ftyp", []byte("isom\x00\x00\x02\x00isom"))

	var b bytes.Buffer
	b.Write(ftypBox)
	b.Write(moovBox)
	return b.Bytes()
}

func TestBot_StatusAndFilesCommands(t *testing.T) {
	bot, mock, _, _ := newTestBot(t)
	ctx := context.Background()

	// Неавторизованный пользователь игнорируется.
	if err := bot.handleMessage(ctx, &tg.Message{
		PeerID:  &tg.PeerUser{UserID: 999},
		Message: "/status",
	}); err != nil {
		t.Fatalf("handleMessage unauthorized failed: %v", err)
	}
	if mock.last().Text != "" {
		t.Fatal("expected unauthorized message to produce no reply")
	}

	// Авторизованный /status.
	if err := bot.handleMessage(ctx, &tg.Message{
		PeerID:  &tg.PeerUser{UserID: 42},
		Message: "/status",
	}); err != nil {
		t.Fatalf("handleMessage /status failed: %v", err)
	}
	if !strings.Contains(mock.last().Text, "Состояние MediaHub:") {
		t.Fatalf("unexpected /status output: %q", mock.last().Text)
	}

	// Авторизованный /files показывает корневые каталоги.
	if err := bot.handleMessage(ctx, &tg.Message{
		PeerID:  &tg.PeerUser{UserID: 42},
		Message: "/files",
	}); err != nil {
		t.Fatalf("handleMessage /files failed: %v", err)
	}
	last := mock.last()
	if !strings.Contains(last.Text, "/media") || len(last.Rows) == 0 {
		t.Fatalf("unexpected /files output: %+v", last)
	}
}

func TestBot_CompletedMP4TagOneClickAndSeasonMode(t *testing.T) {
	bot, mock, jobs, root := newTestBot(t)
	ctx := context.Background()

	// Симулируем уже скачанный файл rw172.mp4 со встроенным тегом ©nam.
	pendingRel := "downloads/completed/pending_10_rw172.mp4"
	pendingAbs := filepath.Join(root, pendingRel)
	if err := os.WriteFile(pendingAbs, buildMP4Fixture("Ayda!.S01.E01.2026.WEB-DL.2160p.SDR"), 0o644); err != nil {
		t.Fatalf("write mp4 fixture: %v", err)
	}

	refRaw, _ := json.Marshal(tgSourceRef{
		UserID:        42,
		MessageID:     10,
		FileName:      "rw172.mp4",
		NeedsClassify: true,
	})
	job, err := jobs.Create(ctx, domain.DownloadJob{
		SourceType: domain.SourceTelegram,
		SourceRef:  string(refRaw),
		Status:     domain.JobStatusCompleted,
		TargetPath: pendingRel,
		TotalBytes: 128,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	bot.NotifyJobCompleted(ctx, job)
	last := mock.last()
	if !strings.Contains(last.Text, "series/Ayda! (2026)/Season 01/Ayda! S01E01.mp4") {
		t.Fatalf("expected 1-click MP4 tag suggestion, got: %q", last.Text)
	}
	if len(last.Rows) == 0 || len(last.Rows[0]) == 0 || !strings.HasPrefix(last.Rows[0][0].Data, "m:ok:") {
		t.Fatalf("expected m:ok button, got: %+v", last.Rows)
	}

	// Нажимаем кнопку сохранения в 1 клик.
	if err := bot.handleCallback(ctx, &tg.UpdateBotCallbackQuery{
		QueryID: 1,
		UserID:  42,
		MsgID:   55,
		Data:    []byte(last.Rows[0][0].Data),
	}); err != nil {
		t.Fatalf("handleCallback m:ok failed: %v", err)
	}

	targetAbs := filepath.Join(root, "series", "Ayda! (2026)", "Season 01", "Ayda! S01E01.mp4")
	if _, err := os.Stat(targetAbs); err != nil {
		t.Fatalf("expected promoted file at %q: %v", targetAbs, err)
	}

	// Включаем режим заливки сезона для этого сериала с E02 и отправляем следующее видео rw173.mp4.
	tok := bot.savePathToken("Ayda! (2026)")
	if err := bot.handleCallback(ctx, &tg.UpdateBotCallbackQuery{
		QueryID: 2,
		UserID:  42,
		MsgID:   56,
		Data:    []byte("s:on:" + tok + ":1:2"),
	}); err != nil {
		t.Fatalf("enable season mode failed: %v", err)
	}

	if err := bot.handleIncomingVideo(ctx, 42, 11, &tg.Document{
		ID:       900,
		Size:     2048,
		MimeType: "video/mp4",
	}, "rw173.mp4", ""); err != nil {
		t.Fatalf("handleIncomingVideo in season mode failed: %v", err)
	}

	active, err := jobs.ListActive(ctx)
	if err != nil || len(active) != 1 {
		t.Fatalf("expected 1 queued job in season mode, got len=%d err=%v", len(active), err)
	}
	if active[0].TargetPath != "series/Ayda! (2026)/Season 01/Ayda! S01E02.mp4" {
		t.Fatalf("unexpected season-mode TargetPath: %q", active[0].TargetPath)
	}

	// Следующая серия должна уже быть E03.
	st, ok := bot.getSeasonMode(ctx, 42)
	if !ok || st.NextEpisode != 3 {
		t.Fatalf("expected NextEpisode=3, got %+v ok=%v", st, ok)
	}
}

func TestBot_IncomingURL_EnqueuesAndBlocksSSRF(t *testing.T) {
	bot, mock, jobs, _ := newTestBot(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// 1. С продакшен SafeHTTPClient ссылка на loopback должна отклоняться (SSRF).
	safeReg, err := sources.NewRegistry(security.NewSafeHTTPClient(3 * time.Second))
	if err != nil {
		t.Fatalf("NewRegistry(safe): %v", err)
	}
	bot.opts.Sources = safeReg

	if err := bot.handleMessage(ctx, &tg.Message{
		PeerID:  &tg.PeerUser{UserID: 42},
		Message: srv.URL + "/Big.Buck.Bunny.2008.mp4",
	}); err != nil {
		t.Fatalf("handleMessage SSRF URL failed: %v", err)
	}
	if !strings.Contains(mock.last().Text, "Ссылка отклонена") {
		t.Fatalf("expected SSRF rejection message, got: %q", mock.last().Text)
	}

	// 2. С разрешённым тестовым клиентом ссылка ставится в очередь с SourceURL.
	tr := srv.Client().Transport.(*http.Transport).Clone()
	targetAddr := srv.Listener.Addr().String()
	tr.DialContext = func(dialCtx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(dialCtx, network, targetAddr)
	}
	testReg, err := sources.NewRegistry(&http.Client{Transport: tr})
	if err != nil {
		t.Fatalf("NewRegistry(test): %v", err)
	}
	bot.opts.Sources = testReg

	if err := bot.handleMessage(ctx, &tg.Message{
		PeerID:  &tg.PeerUser{UserID: 42},
		Message: "http://media.example.test/Big.Buck.Bunny.2008.mp4",
	}); err != nil {
		t.Fatalf("handleMessage valid URL failed: %v", err)
	}
	if !strings.Contains(mock.last().Text, "URL-задача #") {
		t.Fatalf("expected queued URL message, got: %q", mock.last().Text)
	}

	active, err := jobs.ListActive(ctx)
	if err != nil || len(active) != 1 || active[0].SourceType != domain.SourceURL {
		t.Fatalf("expected 1 active URL job, got active=%+v err=%v", active, err)
	}
	if active[0].TargetPath != "movies/Big Buck Bunny (2008)/Big Buck Bunny (2008).mp4" {
		t.Fatalf("unexpected URL job TargetPath: %q", active[0].TargetPath)
	}
}
