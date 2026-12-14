package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/downloader"
	"github.com/kanef1/mediahub/internal/security"
)

const streamBufferBytes = 64 * 1024

// URLSourceRef хранится в download_jobs.source_ref для загрузок по разрешённым URL.
type URLSourceRef struct {
	UserID        int64  `json:"user_id"`
	URL           string `json:"url"`
	OriginalURL   string `json:"original_url"`
	Provider      string `json:"provider"`
	FileName      string `json:"file_name"`
	Title         string `json:"title,omitempty"`
	NeedsClassify bool   `json:"needs_classify"`
}

// URLHandler реализует downloader.Handler для скачивания разрешённых HTTP/HTTPS URL.
type URLHandler struct {
	client           *http.Client
	maxFileSizeBytes int64
}

// NewURLHandler создаёт обработчик URL-загрузок поверх SSRF-безопасного http.Client.
func NewURLHandler(client *http.Client, maxFileSizeBytes int64) (*URLHandler, error) {
	if client == nil {
		return nil, fmt.Errorf("http client must not be nil")
	}
	if maxFileSizeBytes <= 0 {
		maxFileSizeBytes = 4 * 1024 * 1024 * 1024
	}
	return &URLHandler{
		client:           client,
		maxFileSizeBytes: maxFileSizeBytes,
	}, nil
}

// Download потоково скачивает видеофайл по разрешённому URL в dst с отчётом о прогрессе.
func (h *URLHandler) Download(ctx context.Context, job domain.DownloadJob, dst io.Writer, onProgress downloader.ProgressFunc) (int64, error) {
	var ref URLSourceRef
	if err := json.Unmarshal([]byte(job.SourceRef), &ref); err != nil {
		return 0, fmt.Errorf("decode url source ref: %w", err)
	}

	u, err := url.Parse(strings.TrimSpace(ref.URL))
	if err != nil {
		return 0, fmt.Errorf("parse download url: %w", err)
	}
	if err := security.ValidateHTTPURL(ctx, u); err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("build GET request: %w", err)
	}
	req.Header.Set("User-Agent", "MediaHub/1.0")

	resp, err := h.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("download url: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("remote server returned HTTP %d", resp.StatusCode)
	}

	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if strings.HasPrefix(ct, "text/html") {
		return 0, fmt.Errorf("%w: server returned text/html instead of video", ErrUnsupportedSource)
	}

	total := resp.ContentLength
	if total > h.maxFileSizeBytes {
		return 0, fmt.Errorf("%w: content-length %d > %d", domain.ErrFileTooLarge, total, h.maxFileSizeBytes)
	}

	buf := make([]byte, streamBufferBytes)
	var downloaded int64

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written, writeErr := dst.Write(buf[:n])
			downloaded += int64(written)
			if writeErr != nil {
				return downloaded, writeErr
			}
			if onProgress != nil {
				onProgress(downloaded, total)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return downloaded, readErr
		}
	}

	return downloaded, nil
}
