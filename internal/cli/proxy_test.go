package cli

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// tcpFake is a backend with the daemon's tunnel: each tunnel is one end of a
// pipe whose other end echoes in upper case.
type tcpFake struct {
	*fakeBackend
}

func (f *tcpFake) ProxyTCP(_ context.Context, name string, port int) (net.Conn, error) {
	f.rec("proxytcp " + name + " " + strconv.Itoa(port))
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		buf := make([]byte, 64)
		for {
			n, err := b.Read(buf)
			if err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond) // the answer comes after the client's half-close
			if _, err := b.Write([]byte(strings.ToUpper(string(buf[:n])))); err != nil {
				return
			}
		}
	}()
	return a, nil
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestProxyCommand(t *testing.T) {
	fb := &tcpFake{fakeBackend: &fakeBackend{envs: []backend.Env{{Name: "dev1", Status: "running", IP: "10.0.0.5"}}}}
	a, out, errb := newApp(fb.fakeBackend, "", "")
	a.Backend = fb
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- a.Execute(ctx, []string{"proxy", "dev1", strconv.Itoa(port) + ":5432"}) }()

	var conn net.Conn
	var err error
	for i := 0; i < 200; i++ {
		conn, err = net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.TCPConn).CloseWrite() // a client that is done sending still gets the answer
	buf := make([]byte, 64)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "PING" {
		t.Fatalf("read %q %v", buf[:n], err)
	}
	conn.Close()
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errb)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not stop on context end")
	}
	if !strings.Contains(out.String(), "listening on 127.0.0.1:"+strconv.Itoa(port)+" -> dev1:5432") {
		t.Errorf("output: %s", out)
	}
	if last := fb.calls[len(fb.calls)-1]; last != "proxytcp dev1 5432" {
		t.Errorf("calls: %v", fb.calls)
	}
}

func TestProxyCommandOverSSH(t *testing.T) {
	fb := &fakeBackend{envs: []backend.Env{{Name: "dev1", Status: "running"}}}
	a, _, errb := newApp(fb, "", "")
	if code := a.Execute(context.Background(), []string{"proxy", "dev1", "8080", "15432:5432"}); code == 0 {
		t.Fatal("must fail over SSH")
	}
	if !strings.Contains(errb.String(), "ssh -N -L 8080:localhost:8080 -L 15432:localhost:5432 dev1.pooka") {
		t.Errorf("stderr: %s", errb)
	}
	for _, bad := range []string{"x", "70000", "8080:0", "8080:5432:1"} {
		errb.Reset()
		if code := a.Execute(context.Background(), []string{"proxy", "dev1", bad}); code == 0 || !strings.Contains(errb.String(), "port") {
			t.Errorf("%q: %d %s", bad, code, errb)
		}
	}
	errb.Reset()
	if code := a.Execute(context.Background(), []string{"proxy", "dev1"}); code == 0 || !strings.Contains(errb.String(), "at least one port") {
		t.Errorf("no port: %d %s", code, errb)
	}
}
