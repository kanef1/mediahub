package tgbot

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gotd/td/telegram/dcs"
	"golang.org/x/net/proxy"
)

// BuildProxyDialer создаёт dcs.DialFunc для SOCKS5 или HTTP CONNECT прокси.
// Используется исключительно для MTProto-трафика Telegram.
func BuildProxyDialer(rawURL string) (dcs.DialFunc, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, nil
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("parse TG_PROXY_URL: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("TG_PROXY_URL must contain host")
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "socks5", "socks5h":
		return buildSOCKS5Dialer(u)
	case "http", "https":
		return buildHTTPConnectDialer(u, scheme == "https"), nil
	default:
		return nil, fmt.Errorf("unsupported TG_PROXY_URL scheme %q", u.Scheme)
	}
}

func buildSOCKS5Dialer(u *url.URL) (dcs.DialFunc, error) {
	var auth *proxy.Auth
	if u.User != nil {
		password, _ := u.User.Password()
		auth = &proxy.Auth{
			User:     u.User.Username(),
			Password: password,
		}
	}

	baseDialer := &net.Dialer{Timeout: 10 * time.Second}
	dialer, err := proxy.SOCKS5("tcp", u.Host, auth, baseDialer)
	if err != nil {
		return nil, fmt.Errorf("create socks5 dialer: %w", err)
	}

	if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
		return ctxDialer.DialContext, nil
	}
	return func(_ context.Context, network, addr string) (net.Conn, error) {
		return dialer.Dial(network, addr)
	}, nil
}

func buildHTTPConnectDialer(u *url.URL, useTLS bool) dcs.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		baseDialer := &net.Dialer{Timeout: 10 * time.Second}

		var (
			conn net.Conn
			err  error
		)
		if useTLS {
			tlsDialer := &tls.Dialer{
				NetDialer: baseDialer,
				Config: &tls.Config{
					ServerName: u.Hostname(),
					MinVersion: tls.VersionTLS12,
				},
			}
			conn, err = tlsDialer.DialContext(ctx, network, u.Host)
		} else {
			conn, err = baseDialer.DialContext(ctx, network, u.Host)
		}
		if err != nil {
			return nil, fmt.Errorf("dial proxy %s: %w", u.Host, err)
		}

		req := &http.Request{
			Method: http.MethodConnect,
			URL:    &url.URL{Opaque: addr},
			Host:   addr,
			Header: make(http.Header),
		}
		if u.User != nil {
			creds := u.User.Username()
			if pass, hasPass := u.User.Password(); hasPass {
				creds += ":" + pass
			}
			req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(creds)))
		}

		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		if err := req.Write(conn); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("write CONNECT request: %w", err)
		}

		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("read CONNECT response: %w", err)
		}
		_ = resp.Body.Close()
		_ = conn.SetDeadline(time.Time{})

		if resp.StatusCode != http.StatusOK {
			_ = conn.Close()
			return nil, fmt.Errorf("proxy CONNECT rejected with status %d", resp.StatusCode)
		}

		return &bufferedConn{Conn: conn, br: br}, nil
	}
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}
