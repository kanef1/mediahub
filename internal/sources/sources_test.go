package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
	"github.com/kanef1/mediahub/internal/security"
)

func TestRegistry_BlocksSSRFWithSafeHTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("video"))
	}))
	defer srv.Close()

	reg, err := NewRegistry(security.NewSafeHTTPClient(5 * time.Second))
	if err != nil {
		t.Fatalf("NewRegistry failed: %v", err)
	}

	_, err = reg.Resolve(context.Background(), srv.URL+"/movie.mp4")
	if !errors.Is(err, security.ErrForbiddenIP) {
		t.Fatalf("expected ErrForbiddenIP via SafeHTTPClient, got: %v", err)
	}
}

func TestProviders_DirectHTTP_InternetArchive_Wikimedia(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Length", "11")
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write([]byte("mp4-content"))

		case "/page.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)

		case "/metadata/big_buck_bunny":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"metadata":{"title":"Big Buck Bunny (2008)"},
				"files":[
					{"name":"thumb.jpg","format":"JPEG","size":"1024"},
					{"name":"bbb_1080p.mp4","format":"MPEG4","size":"52428800"}
				]
			}`))

		case "/w/api.php":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"query":{
					"pages":{
						"123":{
							"title":"File:Elephants_Dream.webm",
							"imageinfo":[{
								"url":"https://upload.wikimedia.org/wikipedia/commons/e/ed/Elephants_Dream.webm",
								"size":1234567,
								"mime":"video/webm"
							}]
						}
					}
				}
			}`))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := routedClientForTest(srv)
	baseURL := "http://media.example.test"

	// 1. DirectHTTP: видео допускается, HTML отклоняется.
	direct := &DirectHTTPProvider{client: client}
	regDirect := NewRegistryWithProviders(client, direct)

	res, err := regDirect.Resolve(context.Background(), baseURL+"/movie.mp4")
	if err != nil {
		t.Fatalf("DirectHTTP resolve failed: %v", err)
	}
	if res.FileName != "movie.mp4" || res.SizeBytes != 11 || res.Provider != "direct_http" {
		t.Fatalf("unexpected direct resolved media: %+v", res)
	}

	if _, err := regDirect.Resolve(context.Background(), baseURL+"/page.html"); !errors.Is(err, ErrUnsupportedSource) {
		t.Fatalf("expected ErrUnsupportedSource for HTML page, got: %v", err)
	}

	// 2. InternetArchive details resolver.
	ia := &InternetArchiveProvider{client: client, baseURL: baseURL}
	iaRes, err := ia.resolveDetails(context.Background(), "big_buck_bunny")
	if err != nil {
		t.Fatalf("InternetArchive resolveDetails failed: %v", err)
	}
	if iaRes.FileName != "bbb_1080p.mp4" || iaRes.SizeBytes != 52428800 || iaRes.Title != "Big Buck Bunny (2008)" {
		t.Fatalf("unexpected InternetArchive resolved media: %+v", iaRes)
	}

	// 3. Wikimedia Commons API resolver.
	wm := &WikimediaProvider{client: client, apiBaseURL: baseURL}
	uWM, _ := http.NewRequest(http.MethodGet, "https://commons.wikimedia.org/wiki/File:Elephants_Dream.webm", nil)
	wmRes, err := wm.Resolve(context.Background(), uWM.URL)
	if err != nil {
		t.Fatalf("Wikimedia resolve failed: %v", err)
	}
	if wmRes.FileName != "Elephants_Dream.webm" || wmRes.SizeBytes != 1234567 || wmRes.Provider != "wikimedia_commons" {
		t.Fatalf("unexpected Wikimedia resolved media: %+v", wmRes)
	}

	// 4. URLHandler потоковое скачивание.
	handler, err := NewURLHandler(client, 1024*1024)
	if err != nil {
		t.Fatalf("NewURLHandler failed: %v", err)
	}
	refRaw, _ := json.Marshal(URLSourceRef{
		UserID:   42,
		URL:      baseURL + "/movie.mp4",
		FileName: "movie.mp4",
	})
	var dst bytes.Buffer
	var lastProgress int64
	written, err := handler.Download(context.Background(), domain.DownloadJob{
		SourceType: domain.SourceURL,
		SourceRef:  string(refRaw),
	}, &dst, func(downloaded, _ int64) {
		lastProgress = downloaded
	})
	if err != nil {
		t.Fatalf("URLHandler.Download failed: %v", err)
	}
	if written != 11 || lastProgress != 11 || dst.String() != "mp4-content" {
		t.Fatalf("unexpected download result: written=%d progress=%d body=%q", written, lastProgress, dst.String())
	}
}

func routedClientForTest(srv *httptest.Server) *http.Client {
	tr := srv.Client().Transport.(*http.Transport).Clone()
	targetAddr := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, targetAddr)
	}
	return &http.Client{Transport: tr}
}
