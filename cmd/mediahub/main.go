package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/kanef1/mediahub/internal/config"
	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/downloader"
	"github.com/kanef1/mediahub/internal/jellyfin"
	"github.com/kanef1/mediahub/internal/library"
	"github.com/kanef1/mediahub/internal/security"
	"github.com/kanef1/mediahub/internal/sources"
	"github.com/kanef1/mediahub/internal/storage/sqlite"
	"github.com/kanef1/mediahub/internal/sysmon"
	"github.com/kanef1/mediahub/internal/tgbot"
)

func main() {
	healthcheckMode := flag.Bool("healthcheck", false, "run HTTP /health probe and exit")
	flag.Parse()

	if *healthcheckMode {
		os.Exit(runHealthcheckProbe())
	}

	if err := run(); err != nil {
		slog.Error("mediahub exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	logger.Info("starting mediahub",
		"media_root", cfg.MediaRoot,
		"db_path", cfg.DBPath,
		"health_addr", cfg.HealthAddr,
		"download_workers", cfg.DownloadWorkers,
	)

	jail, err := security.NewPathJail(cfg.MediaRoot)
	if err != nil {
		return fmt.Errorf("init media path jail: %w", err)
	}

	libMgr, err := library.NewManager(jail)
	if err != nil {
		return fmt.Errorf("init library manager: %w", err)
	}
	if err := libMgr.EnsureBaseDirs(); err != nil {
		return fmt.Errorf("init media directories: %w", err)
	}

	db, err := sqlite.Open(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("init sqlite: %w", err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			logger.Error("failed to close sqlite", "error", closeErr)
		}
	}()

	mon := sysmon.NewMonitor(cfg.MediaRoot, cfg.MinFreeDiskGB)
	if diskStats, err := mon.DiskStats(); err != nil {
		logger.Warn("failed to collect initial disk stats", "error", err)
	} else {
		logger.Info("media storage initialized",
			"available_bytes", diskStats.AvailableBytes,
			"total_bytes", diskStats.TotalBytes,
			"min_free_gb", cfg.MinFreeDiskGB,
		)
	}

	jfClient := jellyfin.NewClient(cfg.JellyfinURL, cfg.JellyfinAPIKey, cfg.HTTPTimeout)
	go func() {
		pingCtx, pingCancel := context.WithTimeout(ctx, 2*time.Second)
		defer pingCancel()
		if jfInfo, pingErr := jfClient.Ping(pingCtx); pingErr != nil {
			logger.Warn("jellyfin is not reachable yet", "url", cfg.JellyfinURL, "error", pingErr)
		} else {
			logger.Info("connected to jellyfin",
				"server_name", jfInfo.ServerName,
				"version", jfInfo.Version,
			)
		}
	}()

	safeHTTPClient := security.NewSafeHTTPClient(cfg.HTTPTimeout)
	sourceRegistry, err := sources.NewRegistry(safeHTTPClient)
	if err != nil {
		return fmt.Errorf("init sources registry: %w", err)
	}
	urlHandler, err := sources.NewURLHandler(safeHTTPClient, cfg.MaxFileSizeBytes)
	if err != nil {
		return fmt.Errorf("init url handler: %w", err)
	}

	jobRepo, err := sqlite.NewJobRepository(db)
	if err != nil {
		return fmt.Errorf("init job repository: %w", err)
	}
	stateRepo, err := sqlite.NewStateRepository(db)
	if err != nil {
		return fmt.Errorf("init state repository: %w", err)
	}

	var bot *tgbot.Bot
	dlMgr, err := downloader.NewManager(jobRepo, jail, libMgr, mon, downloader.Options{
		Workers:          cfg.DownloadWorkers,
		MaxFileSizeBytes: cfg.MaxFileSizeBytes,
		Logger:           logger,
		OnComplete: func(hookCtx context.Context, job domain.DownloadJob) {
			if jfClient.IsConfigured() && job.Category.IsValid() {
				refreshCtx, cancel := context.WithTimeout(hookCtx, 10*time.Second)
				if err := jfClient.RefreshCategory(refreshCtx, job.Category); err != nil {
					logger.Warn("jellyfin refresh after download failed", "job_id", job.ID, "error", err)
				}
				cancel()
			}
			if bot != nil {
				bot.NotifyJobCompleted(hookCtx, job)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("init downloader manager: %w", err)
	}

	bot, err = tgbot.New(tgbot.Options{
		APIID:            cfg.TGAPIID,
		APIHash:          cfg.TGAPIHash,
		BotToken:         cfg.TGBotToken,
		ProxyURL:         cfg.TGProxyURL,
		SessionPath:      filepath.Join(filepath.Dir(cfg.DBPath), "tg-session.json"),
		AllowedUserIDs:   cfg.AllowedTelegramUserIDs,
		MaxFileSizeBytes: cfg.MaxFileSizeBytes,
		Logger:           logger,
		Jail:             jail,
		Library:          libMgr,
		Sysmon:           mon,
		Jellyfin:         jfClient,
		Downloader:       dlMgr,
		Sources:          sourceRegistry,
		State:            stateRepo,
		Jobs:             jobRepo,
	})
	if err != nil {
		return fmt.Errorf("init telegram bot: %w", err)
	}
	dlMgr.RegisterHandler(domain.SourceTelegram, bot)
	dlMgr.RegisterHandler(domain.SourceURL, urlHandler)

	if err := dlMgr.Start(ctx); err != nil {
		return fmt.Errorf("start downloader manager: %w", err)
	}

	if bot.IsConfigured() {
		go func() {
			if err := bot.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("telegram bot stopped with error", "error", err)
			}
		}()
	} else {
		logger.Warn("telegram bot disabled: TG_API_ID, TG_API_HASH or TG_BOT_TOKEN is not set")
	}

	srv := newHealthServer(cfg.HealthAddr, db, logger)
	errCh := make(chan error, 1)
	go func() {
		logger.Info("healthcheck server listening", "addr", cfg.HealthAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case srvErr := <-errCh:
		if srvErr != nil {
			stop()
			dlMgr.Wait()
			return fmt.Errorf("health server failed: %w", srvErr)
		}
	}

	stop()
	dlMgr.Wait()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown health server: %w", err)
	}

	logger.Info("mediahub stopped cleanly")
	return nil
}

func newHealthServer(addr string, db *sql.DB, logger *slog.Logger) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		w.Header().Set("Content-Type", "application/json")
		if err := db.PingContext(ctx); err != nil {
			logger.Warn("healthcheck db ping failed", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unhealthy"}`))
			return
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
}

func runHealthcheckProbe() int {
	addr := strings.TrimSpace(os.Getenv("HEALTH_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	host, port, err := net.SplitHostPort(addr)
	if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		addr = net.JoinHostPort("127.0.0.1", port)
	}

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/health")
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
