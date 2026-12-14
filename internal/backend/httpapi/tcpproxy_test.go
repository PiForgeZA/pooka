package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
	"github.com/PiForgeZA/pooka/internal/daemon"
	"github.com/PiForgeZA/pooka/internal/proxy"
)

func TestProxyTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 64)
				n, _ := conn.Read(buf)
				conn.Write([]byte("echo:" + string(buf[:n])))
			}()
		}
	}()
	fb := backendtest.New()
	s := daemon.New(fb, "secret")
	s.TCP = &proxy.Proxy{Backend: fb, Org: "local", Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasSuffix(addr, ":5432") {
			return net.Dial("tcp", ln.Addr().String())
		}
		return nil, errors.New("connection refused")
	}}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	c := New(ts.URL, "secret")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := c.ProxyTCP(ctx, "dev1", 5432)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "echo:ping" {
		t.Fatalf("read %q %v", buf[:n], err)
	}
	conn.Close()

	conn, err = c.ProxyTCP(ctx, "dev1", 9)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(buf)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || !strings.Contains(ce.Reason, "nothing listens on port 9") {
		t.Errorf("closed port: %v", err)
	}
	conn.Close()

	if _, err := c.ProxyTCP(ctx, "nope", 5432); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown env: %v", err)
	}
}
