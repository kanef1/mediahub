package jellyfin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
)

func TestClient_Ping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/System/Info/Public" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Id":"srv-1","ServerName":"HomeJelly","Version":"10.10.0","StartupWizardCompleted":true}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "", 5*time.Second)
	info, err := client.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	if info.ServerName != "HomeJelly" || info.Version != "10.10.0" {
		t.Fatalf("unexpected server info: %+v", info)
	}
}

func TestClient_RefreshCategory_TargetedAndFallback(t *testing.T) {
	var targetedCalled atomic.Bool
	var refreshAllCalled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/Library/VirtualFolders":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"Name":"Movies","ItemId":"lib-movies","Locations":["/media/movies"]},
				{"Name":"Series","ItemId":"lib-series","Locations":["/media/series"]}
			]`))
		case "/Items/lib-series/Refresh":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			targetedCalled.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case "/Library/Refresh":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			refreshAllCalled.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "secret-token", 5*time.Second)

	if err := client.RefreshCategory(context.Background(), domain.CategorySeries); err != nil {
		t.Fatalf("RefreshCategory(series) failed: %v", err)
	}
	if !targetedCalled.Load() {
		t.Fatal("expected targeted /Items/lib-series/Refresh call")
	}

	// Для cartoons папка не настроена в VirtualFolders — должен сработать fallback на RefreshAll.
	if err := client.RefreshCategory(context.Background(), domain.CategoryCartoons); err != nil {
		t.Fatalf("RefreshCategory(cartoons) fallback failed: %v", err)
	}
	if !refreshAllCalled.Load() {
		t.Fatal("expected fallback /Library/Refresh call")
	}
}

func TestClient_RequiresAPIKeyForRefresh(t *testing.T) {
	client := NewClient("http://jellyfin:8096", "", 5*time.Second)
	err := client.RefreshAll(context.Background())
	if !errors.Is(err, domain.ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got: %v", err)
	}
}
