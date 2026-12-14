package security

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip     string
		public bool
	}{
		{"127.0.0.1", false},
		{"::1", false},
		{"10.0.0.1", false},
		{"172.17.0.2", false},   // Docker bridge
		{"172.31.255.1", false}, // RFC1918 upper bound
		{"192.168.1.1", false},
		{"169.254.169.254", false}, // Cloud metadata
		{"100.64.0.1", false},      // CGNAT / Tailscale
		{"0.0.0.0", false},
		{"255.255.255.255", false},
		{"::ffff:127.0.0.1", false}, // IPv4-mapped IPv6 bypass attempt
		{"::ffff:10.0.0.5", false},  // IPv4-mapped IPv6 bypass attempt
		{"fe80::1%eth0", false},
		{"fc00::1", false},
		{"1.1.1.1", true},
		{"8.8.8.8", true},
		{"2606:4700:4700::1111", true},
	}

	for _, tc := range cases {
		t.Run(tc.ip, func(t *testing.T) {
			addr, err := netip.ParseAddr(tc.ip)
			if err != nil {
				t.Fatalf("parse addr %q: %v", tc.ip, err)
			}
			if got := IsPublicIP(addr); got != tc.public {
				t.Fatalf("IsPublicIP(%q) = %v, want %v", tc.ip, got, tc.public)
			}
		})
	}
}

func TestSafeHTTPClient_BlocksLoopbackServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSafeHTTPClient(5 * time.Second)
	resp, err := client.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected SSRF block for %s, got response", srv.URL)
	}
	if !errors.Is(err, ErrForbiddenIP) {
		t.Fatalf("expected ErrForbiddenIP, got: %v", err)
	}
}

func TestSafeHTTPClient_BlocksUnsupportedSchemes(t *testing.T) {
	client := NewSafeHTTPClient(5 * time.Second)
	resp, err := client.Get("file:///etc/passwd")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected error for file:// scheme")
	}
}

func TestValidateHTTPURL_BlocksPrivateIPLiteralsAndBadSchemes(t *testing.T) {
	client := NewSafeHTTPClient(5 * time.Second)
	req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	err = client.CheckRedirect(req, nil)
	if !errors.Is(err, ErrForbiddenIP) {
		t.Fatalf("expected ErrForbiddenIP on redirect to metadata IP, got: %v", err)
	}

	tooMany := make([]*http.Request, defaultMaxRedirects)
	err = client.CheckRedirect(req, tooMany)
	if !errors.Is(err, ErrUnsafeRedirect) {
		t.Fatalf("expected ErrUnsafeRedirect on redirect limit, got: %v", err)
	}
}
