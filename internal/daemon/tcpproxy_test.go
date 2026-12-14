package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
	"github.com/PiForgeZA/pooka/internal/proxy"
)

// echoListener accepts connections and writes back what it reads, in upper
// case so a test can tell an echo from its own bytes.
func echoListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					if _, err := conn.Write([]byte(strings.ToUpper(string(buf[:n])))); err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln
}

// proxyServer serves the API with a TCP proxy whose dials land on the echo
// listener for port 5432 and fail for every other port.
func proxyServer(t *testing.T, fb *backendtest.Fake) (*httptest.Server, *Server) {
	t.Helper()
	echo := echoListener(t)
	s := New(fb, "secret")
	s.TCP = &proxy.Proxy{Backend: fb, Org: "local", Poll: 5 * time.Millisecond, StartWait: 2 * time.Second,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasSuffix(addr, ":5432") {
				return net.Dial("tcp", echo.Addr().String())
			}
			return nil, errors.New("connection refused")
		}}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s
}

func openTunnel(t *testing.T, ctx context.Context, ts *httptest.Server, name, init string) *websocket.Conn {
	t.Helper()
	c := dialWS(t, ctx, ts, "/v1/sprites/"+name+"/proxy")
	if err := c.Write(ctx, websocket.MessageText, []byte(init)); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTCPProxy(t *testing.T) {
	fb := backendtest.New()
	ts, s := proxyServer(t, fb)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := openTunnel(t, ctx, ts, "dev1", `{"host":"localhost","port":5432}`)
	if err := c.Write(ctx, websocket.MessageBinary, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "HELLO" {
		t.Fatalf("echo: %v %v %q", err, typ, data)
	}
	c.Close(websocket.StatusNormalClosure, "")
	s.mu.Lock()
	_, active := s.activity["dev1"]
	s.mu.Unlock()
	if !active {
		t.Error("a proxy connection must be activity")
	}

	// A stopped environment is woken first.
	c = openTunnel(t, ctx, ts, "dev2", `{"host":"localhost","port":5432}`)
	_ = c.Write(ctx, websocket.MessageBinary, []byte("wake"))
	if _, data, err = c.Read(ctx); err != nil || string(data) != "WAKE" {
		t.Fatalf("after wake: %v %q", err, data)
	}
	c.Close(websocket.StatusNormalClosure, "")
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "start dev2") {
		t.Errorf("calls: %v", fb.Calls)
	}
}

func TestTCPProxyRejects(t *testing.T) {
	fb := backendtest.New()
	ts, s := proxyServer(t, fb)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cases := []struct {
		init   string
		status websocket.StatusCode
		reason string
	}{
		{`{"host":"example.com","port":5432}`, websocket.StatusPolicyViolation, "host must be localhost"},
		{`{"host":"localhost","port":0}`, websocket.StatusPolicyViolation, "port must be 1 to 65535"},
		{`not json`, websocket.StatusPolicyViolation, "first message"},
		{`{"host":"localhost","port":9}`, websocket.StatusInternalError, "nothing listens on port 9"},
	}
	for _, tc := range cases {
		c := openTunnel(t, ctx, ts, "dev1", tc.init)
		_, _, err := c.Read(ctx)
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != tc.status || !strings.Contains(ce.Reason, tc.reason) {
			t.Errorf("%s: got %v, want %d %q", tc.init, err, tc.status, tc.reason)
		}
		c.CloseNow()
	}

	resp, _ := do(t, ts, "GET", "/v1/sprites/nope/proxy", nil, "secret")
	if resp.StatusCode != 404 {
		t.Errorf("unknown env: %d", resp.StatusCode)
	}
	s.TCP = nil
	resp, body := do(t, ts, "GET", "/v1/sprites/dev1/proxy", nil, "secret")
	if resp.StatusCode != 501 || !strings.Contains(string(body), "not configured") {
		t.Errorf("no dialer: %d %s", resp.StatusCode, body)
	}
}

// The tunnel ends when the inside closes.
func TestTCPProxyInsideCloses(t *testing.T) {
	fb := backendtest.New()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		conn.Write([]byte("bye"))
		conn.Close()
	}()
	s := New(fb, "secret")
	s.TCP = &proxy.Proxy{Backend: fb, Org: "local", Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return net.Dial("tcp", ln.Addr().String())
	}}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := openTunnel(t, ctx, ts, "dev1", `{"host":"localhost","port":1}`)
	nc := websocket.NetConn(ctx, c, websocket.MessageBinary)
	all, err := io.ReadAll(nc)
	if string(all) != "bye" {
		t.Fatalf("read %q %v", all, err)
	}
}
