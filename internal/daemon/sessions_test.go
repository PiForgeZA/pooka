package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
)

// chatty writes one line, then echoes stdin until the context ends, like a shell.
func chatty(ended chan<- struct{}) execOverride {
	return execOverride{Backend: backendtest.New(), run: func(ctx context.Context, _ string, _ []string, o backend.ExecOptions) (int, error) {
		defer close(ended)
		io.WriteString(o.Stdout, "hello\n")
		if o.Stdin == nil {
			<-ctx.Done()
			return 130, nil
		}
		go func() {
			buf := make([]byte, 64)
			for {
				n, err := o.Stdin.Read(buf)
				if n > 0 {
					o.Stdout.Write(append([]byte("echo:"), buf[:n]...))
				}
				if err != nil {
					return
				}
			}
		}()
		<-ctx.Done()
		return 130, nil
	}}
}

func dialWS(t *testing.T, ctx context.Context, ts *httptest.Server, path string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + path
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(16 << 20)
	return c
}

// readUntil collects stdout until want appears or the context ends.
func readUntil(t *testing.T, ctx context.Context, c *websocket.Conn, want string) (info map[string]any, out string) {
	t.Helper()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v (got %q)", err, out)
		}
		switch typ {
		case websocket.MessageText:
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			if m["type"] == "session_info" {
				info = m
			}
		case websocket.MessageBinary:
			if len(data) > 1 && data[0] == frameStdout {
				out += string(data[1:])
			}
		}
		if strings.Contains(out, want) {
			return info, out
		}
	}
}

func sessionCount(s *Server) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A kept session survives its owner leaving; a later client gets the buffer
// and can type into the process; a kill ends it.
func TestKeptSessionReplaysAndShares(t *testing.T) {
	ended := make(chan struct{})
	s := New(chatty(ended), "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	owner := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec?cmd=sh&stdin=true&max_run_after_disconnect=30")
	info, _ := readUntil(t, ctx, owner, "hello\n")
	if info["is_owner"] != true {
		t.Fatalf("owner session_info: %v", info)
	}
	id := info["session_id"].(string)
	owner.CloseNow()

	time.Sleep(100 * time.Millisecond)
	if sessionCount(s) != 1 {
		t.Fatal("kept session ended with its owner")
	}
	_, body := do(t, ts, "GET", "/v1/sprites/dev1/exec", nil, "secret")
	if !strings.Contains(string(body), `"id":"`+id+`"`) {
		t.Fatalf("list: %s", body)
	}

	second := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec/"+id+"?rows=10&cols=20")
	info, out := readUntil(t, ctx, second, "hello\n")
	if info["is_owner"] != false || !strings.HasPrefix(out, "hello\n") {
		t.Fatalf("attach: %v %q", info, out)
	}
	if err := second.Write(ctx, websocket.MessageBinary, append([]byte{frameStdin}, "hi"...)); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, second, "echo:hi")

	resp, _ := do(t, ts, "POST", "/v1/sprites/dev1/exec/"+id+"/kill", nil, "secret")
	if resp.StatusCode != 200 {
		t.Fatalf("kill: %d", resp.StatusCode)
	}
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("process still running after kill")
	}
	// The attached client sees the exit and a normal close.
	for {
		typ, data, err := second.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Fatalf("close: %v", err)
			}
			break
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"exit"`) {
			continue
		}
	}
	waitFor(t, "session not removed", func() bool { return sessionCount(s) == 0 })
}

// With no client attached, the process ends when max_run_after_disconnect runs out.
func TestKeptSessionTimesOut(t *testing.T) {
	ended := make(chan struct{})
	s := New(chatty(ended), "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	owner := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec?cmd=sh&max_run_after_disconnect=1")
	readUntil(t, ctx, owner, "hello\n")
	owner.CloseNow()
	start := time.Now()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("process outlived the keep time")
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("ended after %s, before the keep time", d)
	}
	waitFor(t, "session not removed", func() bool { return sessionCount(s) == 0 })
}

// A reattach before the timer fires stops it.
func TestReattachStopsTimer(t *testing.T) {
	ended := make(chan struct{})
	s := New(chatty(ended), "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	owner := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec?cmd=sh&max_run_after_disconnect=1")
	info, _ := readUntil(t, ctx, owner, "hello\n")
	id := info["session_id"].(string)
	owner.CloseNow()
	second := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec?id="+id)
	readUntil(t, ctx, second, "hello\n")
	select {
	case <-ended:
		t.Fatal("process ended although a client was attached")
	case <-time.After(1300 * time.Millisecond):
	}
	second.CloseNow()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("process outlived the keep time after the last detach")
	}
}

func TestBadKeepValue(t *testing.T) {
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("GET", ts.URL+"/v1/sprites/dev1/exec?cmd=sh&max_run_after_disconnect=soon", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(body), "max_run_after_disconnect") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestReplayBufferIsBounded(t *testing.T) {
	ss := &session{clients: map[*sessionClient]struct{}{}}
	for i := 0; i < 5; i++ {
		ss.output(frameStdout, make([]byte, bufferLimit/4))
	}
	if ss.frameBytes > bufferLimit || len(ss.frames) != 3 {
		t.Fatalf("frames=%d bytes=%d", len(ss.frames), ss.frameBytes)
	}
}

// A command that ends before its owner is attached must still deliver the exit.
func TestExitBeforeOwnerAttached(t *testing.T) {
	b := execOverride{Backend: backendtest.New(), run: func(_ context.Context, _ string, _ []string, o backend.ExecOptions) (int, error) {
		io.WriteString(o.Stdout, "quick\n")
		return 4, nil
	}}
	s := New(b, "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := dialWS(t, ctx, ts, "/v1/sprites/dev1/exec?cmd=quick&max_run_after_disconnect=5")
	var out string
	gotExit := false
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		if typ == websocket.MessageBinary && len(data) > 0 && data[0] == frameStdout {
			out += string(data[1:])
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"exit_code":4`) {
			gotExit = true
		}
	}
	if out != "quick\n" || !gotExit {
		t.Fatalf("out=%q exit=%v", out, gotExit)
	}
}

// An HTTP POST exec is active for as long as it runs.
func TestPostExecIsActive(t *testing.T) {
	ss := &session{bound: true, clients: map[*sessionClient]struct{}{}, lastOutput: time.Now().Add(-time.Hour)}
	if !ss.active() {
		t.Fatal("request-bound session must be active")
	}
	ss.bound = false
	if ss.active() {
		t.Fatal("detached, silent session must be inactive")
	}
}
