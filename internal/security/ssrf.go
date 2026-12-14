package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrForbiddenIP возвращается при попытке подключения к запрещённому IP-адресу (SSRF).
	ErrForbiddenIP = errors.New("connection to forbidden IP address blocked")
	// ErrUnsafeRedirect возвращается при небезопасном или слишком глубоком редиректе.
	ErrUnsafeRedirect = errors.New("unsafe HTTP redirect blocked")
)

const defaultMaxRedirects = 10

var blockedPrefixes = mustParsePrefixes([]string{
	"0.0.0.0/8",          // "This" network (RFC 1122)
	"10.0.0.0/8",         // Private RFC 1918
	"100.64.0.0/10",      // Shared Address Space / CGNAT (RFC 6598)
	"127.0.0.0/8",        // Loopback
	"169.254.0.0/16",     // Link-local / Cloud metadata
	"172.16.0.0/12",      // Private RFC 1918 (включает стандартные Docker bridge сети)
	"192.0.0.0/24",       // IETF Protocol Assignments
	"192.0.2.0/24",       // TEST-NET-1
	"192.168.0.0/16",     // Private RFC 1918
	"198.18.0.0/15",      // Benchmarking
	"198.51.100.0/24",    // TEST-NET-2
	"203.0.113.0/24",     // TEST-NET-3
	"224.0.0.0/4",        // Multicast
	"240.0.0.0/4",        // Reserved / Broadcast
	"::/128",             // Unspecified
	"::1/128",            // Loopback
	"100::/64",           // Discard-Only
	"2001:db8::/32",      // Documentation
	"fc00::/7",           // Unique local addresses
	"fe80::/10",          // Link-local
	"ff00::/8",           // Multicast
})

// NewSafeHTTPClient создаёт http.Client с SSRF-защитой:
//   - запрет приватных, loopback, link-local, Docker и прочих непубличных IP на уровне net.Dialer.Control;
//   - отключение системного HTTP_PROXY, чтобы нельзя было обойти проверку адреса;
//   - проверка схемы (http/https), IP-литералов и числа переходов при редиректах.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   validateDialAddress,
	}

	transport := &http.Transport{
		Proxy:                 nil, // Запрещаем обход SSRF-проверки через env-прокси.
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= defaultMaxRedirects {
				return fmt.Errorf("%w: stopped after %d redirects", ErrUnsafeRedirect, defaultMaxRedirects)
			}
			return ValidateHTTPURL(req.Context(), req.URL)
		},
	}
}

// ValidateHTTPURL проверяет URL до выполнения запроса или перехода по редиректу.
func ValidateHTTPURL(_ context.Context, u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil URL", ErrUnsafeRedirect)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: unsupported scheme %q", ErrUnsafeRedirect, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrUnsafeRedirect)
	}

	// Если хост указан как IP-литерал, отсекаем сразу до установки соединения.
	if addr, err := netip.ParseAddr(host); err == nil {
		if !IsPublicIP(addr) {
			return fmt.Errorf("%w: %s", ErrForbiddenIP, addr.String())
		}
	}

	return nil
}

// IsPublicIP возвращает true только для публично маршрутизируемых глобальных IP-адресов.
func IsPublicIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}

	// Убираем IPv6 zone и приводим ::ffff:x.x.x.x к обычному IPv4, чтобы исключить обход.
	addr = addr.WithZone("").Unmap()

	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return false
	}

	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}

	return true
}

func validateDialAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: parse dial address %q: %v", ErrForbiddenIP, address, err)
	}

	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: invalid IP %q: %v", ErrForbiddenIP, host, err)
	}

	if !IsPublicIP(addr) {
		return fmt.Errorf("%w: %s", ErrForbiddenIP, addr.String())
	}

	return nil
}

func mustParsePrefixes(raw []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic(fmt.Sprintf("invalid blocked prefix %q: %v", s, err))
		}
		out = append(out, p)
	}
	return out
}
