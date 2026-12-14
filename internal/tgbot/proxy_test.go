package tgbot

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBuildProxyDialer_Validation(t *testing.T) {
	if dialer, err := BuildProxyDialer(""); err != nil || dialer != nil {
		t.Fatalf("expected nil dialer for empty URL, got dialer=%v err=%v", dialer, err)
	}
	if _, err := BuildProxyDialer("ftp://proxy:21"); err == nil {
		t.Fatal("expected error for unsupported proxy scheme")
	}
	if dialer, err := BuildProxyDialer("socks5://user:pass@127.0.0.1:1080"); err != nil || dialer == nil {
		t.Fatalf("expected valid socks5 dialer, got dialer=%v err=%v", dialer, err)
	}
}

func TestBuildProxyDialer_HTTPConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer func() { _ = ln.Close() }()

	gotAuth := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		gotAuth <- req.Method + " " + req.Host + " " + req.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		_, _ = io.WriteString(conn, "pong")
	}()

	dialer, err := BuildProxyDialer("http://alice:secret@" + ln.Addr().String())
	if err != nil {
		t.Fatalf("BuildProxyDialer failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := dialer(ctx, "tcp", "149.154.167.50:443")
	if err != nil {
		t.Fatalf("dial through HTTP CONNECT failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read from proxied conn failed: %v", err)
	}
	if string(buf) != "pong" {
		t.Fatalf("expected pong, got %q", string(buf))
	}

	header := <-gotAuth
	if !strings.HasPrefix(header, "CONNECT 149.154.167.50:443 Basic ") {
		t.Fatalf("unexpected CONNECT request: %q", header)
	}
}
