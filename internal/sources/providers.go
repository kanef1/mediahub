package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/kanef1/mediahub/internal/security"
)

var (
	// ErrUnsupportedSource возвращается для неподдерживаемых доменов, HTML-страниц и защищённых ресурсов.
	ErrUnsupportedSource = errors.New("unsupported or protected URL source")
	// ErrMediaNotFound возвращается, если в открытом источнике не найден подходящий видеофайл.
	ErrMediaNotFound = errors.New("no supported video file found at source")
)

const maxMetadataResponseBytes = 2 << 20 // 2 MB

// ResolvedMedia описывает проверенный прямой видеофайл, полученный от провайдера.
type ResolvedMedia struct {
	DownloadURL string
	FileName    string
	Title       string
	SizeBytes   int64
	ContentType string
	Provider    string
}

// Provider резолвит URL определённого открытого источника в прямой видеофайл.
type Provider interface {
	Name() string
	Match(u *url.URL) bool
	Resolve(ctx context.Context, u *url.URL) (ResolvedMedia, error)
}

// Registry объединяет разрешённые провайдеры URL и общий SSRF-безопасный HTTP-клиент.
type Registry struct {
	client    *http.Client
	providers []Provider
}

// NewRegistry создаёт реестр поддерживаемых провайдеров поверх переданного HTTP-клиента
// (в production должен передаваться security.NewSafeHTTPClient).
func NewRegistry(client *http.Client) (*Registry, error) {
	if client == nil {
		return nil, fmt.Errorf("http client must not be nil")
	}

	r := &Registry{client: client}
	r.providers = []Provider{
		&InternetArchiveProvider{client: client, baseURL: "https://archive.org"},
		&WikimediaProvider{client: client, apiBaseURL: "https://commons.wikimedia.org"},
		&BlenderProvider{direct: &DirectHTTPProvider{client: client, providerName: "blender_open_movies"}},
		&DirectHTTPProvider{client: client, providerName: "direct_http"},
	}
	return r, nil
}

// NewRegistryWithProviders позволяет собрать Registry с кастомным набором провайдеров (для тестов).
func NewRegistryWithProviders(client *http.Client, providers ...Provider) *Registry {
	return &Registry{
		client:    client,
		providers: providers,
	}
}

// Client возвращает настроенный HTTP-клиент реестра.
func (r *Registry) Client() *http.Client {
	return r.client
}

// Resolve проверяет URL через security.ValidateHTTPURL и находит первый подходящий провайдер.
func (r *Registry) Resolve(ctx context.Context, rawURL string) (ResolvedMedia, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ResolvedMedia{}, fmt.Errorf("%w: invalid URL: %v", ErrUnsupportedSource, err)
	}
	if err := security.ValidateHTTPURL(ctx, u); err != nil {
		return ResolvedMedia{}, err
	}

	for _, p := range r.providers {
		if p.Match(u) {
			return p.Resolve(ctx, u)
		}
	}
	return ResolvedMedia{}, fmt.Errorf("%w: no matching provider", ErrUnsupportedSource)
}

// DirectHTTPProvider принимает прямые ссылки на видеофайлы (.mp4, .mkv и др. или Content-Type: video/*).
type DirectHTTPProvider struct {
	client       *http.Client
	providerName string
}

func (p *DirectHTTPProvider) Name() string {
	if p.providerName != "" {
		return p.providerName
	}
	return "direct_http"
}

func (p *DirectHTTPProvider) Match(u *url.URL) bool {
	if u == nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}

func (p *DirectHTTPProvider) Resolve(ctx context.Context, u *url.URL) (ResolvedMedia, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return ResolvedMedia{}, err
	}

	var (
		contentType string
		sizeBytes   int64
		fileName    = path.Base(u.Path)
		finalURL    = u.String()
	)

	resp, err := p.client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
			if base := path.Base(resp.Request.URL.Path); base != "" && base != "/" && base != "." {
				fileName = base
			}
		}
		contentType = strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
		if resp.ContentLength > 0 {
			sizeBytes = resp.ContentLength
		}
		if dispName := filenameFromDisposition(resp.Header.Get("Content-Disposition")); dispName != "" {
			fileName = dispName
		}

		// Если сервер отдал 405 Method Not Allowed на HEAD — допустим проверку по расширению URL.
		if resp.StatusCode >= 400 && resp.StatusCode != http.StatusMethodNotAllowed {
			return ResolvedMedia{}, fmt.Errorf("remote server returned HTTP %d", resp.StatusCode)
		}
	} else if !hasVideoExt(fileName) {
		return ResolvedMedia{}, err
	}

	if strings.HasPrefix(contentType, "text/html") {
		return ResolvedMedia{}, fmt.Errorf("%w: URL points to an HTML page instead of a direct video file", ErrUnsupportedSource)
	}

	isVideoMIME := strings.HasPrefix(contentType, "video/")
	if !isVideoMIME && !hasVideoExt(fileName) {
		return ResolvedMedia{}, fmt.Errorf("%w: URL is not a recognized direct video file", ErrUnsupportedSource)
	}

	if fileName == "" || fileName == "/" || fileName == "." {
		fileName = "video" + extFromContentType(contentType)
	}

	return ResolvedMedia{
		DownloadURL: finalURL,
		FileName:    fileName,
		SizeBytes:   sizeBytes,
		ContentType: contentType,
		Provider:    p.Name(),
	}, nil
}

// InternetArchiveProvider поддерживает archive.org/details/<id> и archive.org/download/...
type InternetArchiveProvider struct {
	client  *http.Client
	baseURL string
}

func (p *InternetArchiveProvider) Name() string { return "internet_archive" }

func (p *InternetArchiveProvider) Match(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "archive.org" || strings.HasSuffix(host, ".archive.org")
}

func (p *InternetArchiveProvider) Resolve(ctx context.Context, u *url.URL) (ResolvedMedia, error) {
	trimmed := strings.Trim(u.Path, "/")
	parts := strings.Split(trimmed, "/")

	if len(parts) >= 2 && parts[0] == "download" && hasVideoExt(parts[len(parts)-1]) {
		direct := &DirectHTTPProvider{client: p.client, providerName: p.Name()}
		return direct.Resolve(ctx, u)
	}

	if len(parts) >= 2 && parts[0] == "details" {
		identifier := parts[1]
		return p.resolveDetails(ctx, identifier)
	}

	return ResolvedMedia{}, fmt.Errorf("%w: expected archive.org/details/<id> or archive.org/download/<id>/<file>", ErrUnsupportedSource)
}

type archiveMetadataResp struct {
	Metadata struct {
		Title string `json:"title"`
	} `json:"metadata"`
	Files []struct {
		Name   string `json:"name"`
		Format string `json:"format"`
		Size   string `json:"size"`
	} `json:"files"`
}

func (p *InternetArchiveProvider) resolveDetails(ctx context.Context, identifier string) (ResolvedMedia, error) {
	apiURL := strings.TrimRight(p.baseURL, "/") + "/metadata/" + url.PathEscape(identifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return ResolvedMedia{}, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return ResolvedMedia{}, fmt.Errorf("query archive.org metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ResolvedMedia{}, fmt.Errorf("archive.org metadata returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataResponseBytes))
	if err != nil {
		return ResolvedMedia{}, err
	}

	var meta archiveMetadataResp
	if err := json.Unmarshal(body, &meta); err != nil {
		return ResolvedMedia{}, fmt.Errorf("decode archive.org metadata: %w", err)
	}

	bestScore := -1
	var bestName string
	var bestSize int64

	for _, f := range meta.Files {
		ext := strings.ToLower(path.Ext(f.Name))
		score := videoFormatScore(ext)
		if score < 0 {
			continue
		}
		var sz int64
		if f.Size != "" {
			_, _ = fmt.Sscan(f.Size, &sz)
		}
		if score > bestScore || (score == bestScore && sz > bestSize) {
			bestScore = score
			bestName = f.Name
			bestSize = sz
		}
	}

	if bestName == "" {
		return ResolvedMedia{}, fmt.Errorf("%w in archive.org item %q", ErrMediaNotFound, identifier)
	}

	dlURL := strings.TrimRight(p.baseURL, "/") + "/download/" + url.PathEscape(identifier) + "/" + escapePathSegments(bestName)
	return ResolvedMedia{
		DownloadURL: dlURL,
		FileName:    path.Base(bestName),
		Title:       strings.TrimSpace(meta.Metadata.Title),
		SizeBytes:   bestSize,
		Provider:    p.Name(),
	}, nil
}

// WikimediaProvider поддерживает commons.wikimedia.org/wiki/File:... и upload.wikimedia.org/...
type WikimediaProvider struct {
	client     *http.Client
	apiBaseURL string
}

func (p *WikimediaProvider) Name() string { return "wikimedia_commons" }

func (p *WikimediaProvider) Match(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "commons.wikimedia.org" || host == "upload.wikimedia.org"
}

func (p *WikimediaProvider) Resolve(ctx context.Context, u *url.URL) (ResolvedMedia, error) {
	host := strings.ToLower(u.Hostname())
	if host == "upload.wikimedia.org" {
		direct := &DirectHTTPProvider{client: p.client, providerName: p.Name()}
		return direct.Resolve(ctx, u)
	}

	idx := strings.Index(u.Path, "File:")
	if idx < 0 {
		return ResolvedMedia{}, fmt.Errorf("%w: expected commons.wikimedia.org/wiki/File:...", ErrUnsupportedSource)
	}
	fileTitle := u.Path[idx:]
	if unescaped, err := url.PathUnescape(fileTitle); err == nil {
		fileTitle = unescaped
	}

	apiURL := fmt.Sprintf(
		"%s/w/api.php?action=query&titles=%s&prop=imageinfo&iiprop=url|size|mime&format=json",
		strings.TrimRight(p.apiBaseURL, "/"),
		url.QueryEscape(fileTitle),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return ResolvedMedia{}, err
	}
	req.Header.Set("User-Agent", "MediaHub/1.0")

	resp, err := p.client.Do(req)
	if err != nil {
		return ResolvedMedia{}, fmt.Errorf("query wikimedia api: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ResolvedMedia{}, fmt.Errorf("wikimedia api returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataResponseBytes))
	if err != nil {
		return ResolvedMedia{}, err
	}

	var parsed struct {
		Query struct {
			Pages map[string]struct {
				Title     string `json:"title"`
				ImageInfo []struct {
					URL  string `json:"url"`
					Size int64  `json:"size"`
					Mime string `json:"mime"`
				} `json:"imageinfo"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ResolvedMedia{}, fmt.Errorf("decode wikimedia api: %w", err)
	}

	for _, page := range parsed.Query.Pages {
		if len(page.ImageInfo) == 0 {
			continue
		}
		info := page.ImageInfo[0]
		mime := strings.ToLower(info.Mime)
		name := strings.TrimPrefix(page.Title, "File:")
		if !strings.HasPrefix(mime, "video/") && !hasVideoExt(name) && !hasVideoExt(info.URL) {
			return ResolvedMedia{}, fmt.Errorf("%w: wikimedia file mime %q is not video", ErrMediaNotFound, info.Mime)
		}
		return ResolvedMedia{
			DownloadURL: info.URL,
			FileName:    name,
			Title:       strings.TrimSuffix(name, path.Ext(name)),
			SizeBytes:   info.Size,
			ContentType: mime,
			Provider:    p.Name(),
		}, nil
	}

	return ResolvedMedia{}, fmt.Errorf("%w: file not found on Wikimedia Commons", ErrMediaNotFound)
}

// BlenderProvider поддерживает прямые ссылки на открытые фильмы Blender (download.blender.org / studio.blender.org).
type BlenderProvider struct {
	direct *DirectHTTPProvider
}

func (p *BlenderProvider) Name() string { return "blender_open_movies" }

func (p *BlenderProvider) Match(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "download.blender.org" || host == "studio.blender.org"
}

func (p *BlenderProvider) Resolve(ctx context.Context, u *url.URL) (ResolvedMedia, error) {
	return p.direct.Resolve(ctx, u)
}

func hasVideoExt(name string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".mp4", ".mkv", ".avi", ".mov", ".webm", ".m4v", ".ts":
		return true
	default:
		return false
	}
}

func videoFormatScore(ext string) int {
	switch strings.ToLower(ext) {
	case ".mp4":
		return 4
	case ".mkv":
		return 3
	case ".webm", ".mov", ".m4v":
		return 2
	case ".avi", ".ts":
		return 1
	default:
		return -1
	}
}

func extFromContentType(ct string) string {
	switch ct {
	case "video/x-matroska":
		return ".mkv"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	default:
		return ".mp4"
	}
}

func filenameFromDisposition(disp string) string {
	if disp == "" {
		return ""
	}
	for _, part := range strings.Split(disp, ";") {
		p := strings.TrimSpace(part)
		if strings.HasPrefix(strings.ToLower(p), "filename=") {
			val := strings.TrimSpace(p[len("filename="):])
			return strings.Trim(val, `"'`)
		}
	}
	return ""
}

func escapePathSegments(p string) string {
	segs := strings.Split(strings.TrimLeft(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
