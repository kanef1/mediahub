package jellyfin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
)

const maxResponseBytes = 1 << 20 // 1 MB

// ServerInfo содержит базовые сведения о сервере Jellyfin из /System/Info/Public.
type ServerInfo struct {
	ID                     string `json:"Id"`
	ServerName             string `json:"ServerName"`
	Version                string `json:"Version"`
	StartupWizardCompleted bool   `json:"StartupWizardCompleted"`
}

type virtualFolder struct {
	Name      string   `json:"Name"`
	ItemID    string   `json:"ItemId"`
	Locations []string `json:"Locations"`
}

// Client инкапсулирует запросы к Jellyfin REST API.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient создаёт клиент Jellyfin API.
func NewClient(baseURL, apiKey string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// IsConfigured возвращает true, если заданы URL и API-ключ Jellyfin.
func (c *Client) IsConfigured() bool {
	return c != nil && c.baseURL != "" && c.apiKey != ""
}

// Ping проверяет доступность Jellyfin и возвращает базовую информацию о сервере.
func (c *Client) Ping(ctx context.Context) (ServerInfo, error) {
	if c == nil || c.baseURL == "" {
		return ServerInfo{}, fmt.Errorf("%w: jellyfin base URL is empty", domain.ErrNotConfigured)
	}

	var info ServerInfo
	if err := c.doJSON(ctx, http.MethodGet, "/System/Info/Public", false, &info); err != nil {
		return ServerInfo{}, fmt.Errorf("ping jellyfin: %w", err)
	}
	return info, nil
}

// RefreshAll запускает полное сканирование всех библиотек Jellyfin.
func (c *Client) RefreshAll(ctx context.Context) error {
	if !c.IsConfigured() {
		return fmt.Errorf("%w: jellyfin URL or API key is empty", domain.ErrNotConfigured)
	}
	if err := c.doJSON(ctx, http.MethodPost, "/Library/Refresh", true, nil); err != nil {
		return fmt.Errorf("refresh all libraries: %w", err)
	}
	return nil
}

// RefreshCategory ищет библиотеку Jellyfin, привязанную к каталогу категории (например, /media/movies),
// и запускает её точечное обновление; если библиотека не сопоставлена, выполняет RefreshAll.
func (c *Client) RefreshCategory(ctx context.Context, category domain.Category) error {
	if !c.IsConfigured() {
		return fmt.Errorf("%w: jellyfin URL or API key is empty", domain.ErrNotConfigured)
	}
	if !category.IsValid() {
		return fmt.Errorf("%w: %q", domain.ErrInvalidCategory, category)
	}

	var folders []virtualFolder
	if err := c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders", true, &folders); err != nil {
		return fmt.Errorf("list virtual folders: %w", err)
	}

	targetSuffix := "/" + string(category)
	for _, folder := range folders {
		if folder.ItemID == "" {
			continue
		}
		for _, loc := range folder.Locations {
			cleaned := strings.TrimRight(strings.ReplaceAll(loc, "\\", "/"), "/")
			if strings.HasSuffix(cleaned, targetSuffix) || cleaned == string(category) {
				endpoint := fmt.Sprintf(
					"/Items/%s/Refresh?Recursive=true&MetadataRefreshMode=Default&ImageRefreshMode=Default",
					url.PathEscape(folder.ItemID),
				)
				if err := c.doJSON(ctx, http.MethodPost, endpoint, true, nil); err != nil {
					return fmt.Errorf("refresh library %q (%s): %w", folder.Name, folder.ItemID, err)
				}
				return nil
			}
		}
	}

	return c.RefreshAll(ctx)
}

func (c *Client) doJSON(ctx context.Context, method, path string, requireAuth bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if requireAuth {
		req.Header.Set("X-Emby-Token", c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200] + "..."
		}
		return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, msg)
	}

	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
