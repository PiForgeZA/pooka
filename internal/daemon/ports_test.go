package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
)

func readPortMsg(t *testing.T, ctx context.Context, c *websocket.Conn) map[string]any {
	t.Helper()
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json: %v %s", err, data)
	}
	return m
}

// The first message is the list; a change in the next snapshot becomes one
// event; a second watcher gets the current list at once; the loop ends when
// the last watcher leaves.
func TestPortsWatch(t *testing.T) {
	fb := backendtest.New()
	port := 8000
	fb.Envs["dev1"] = func(e backend.Env) backend.Env { e.HTTPPort = &port; return e }(fb.Envs["dev1"])
	fb.SetListeners("dev1", []backend.Port{
		{Port: 22, Address: "0.0.0.0", PID: 519, Process: "sshd"},
		{Port: 25, Address: "127.0.0.1", Loopback: true, PID: 490, Process: "master"},
		{Port: 8000, Address: "0.0.0.0", PID: 595, Process: "python3"},
	})
	s := New(fb, "secret")
	s.Domain = "pooka.test"
	s.PortsPoll = 20 * time.Millisecond
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := dialWS(t, ctx, ts, "/v1/sprites/dev1/ports/watch")
	m := readPortMsg(t, ctx, c)
	if m["type"] != "port_list" {
		t.Fatalf("first message: %v", m)
	}
	ports := m["ports"].([]any)
	if len(ports) != 3 {
		t.Fatalf("ports: %v", ports)
	}
	byPort := map[float64]map[string]any{}
	for _, p := range ports {
		pm := p.(map[string]any)
		byPort[pm["port"].(float64)] = pm
	}
	if byPort[22]["address"] != "http://10.0.0.5:22" || byPort[25]["address"] != "" || byPort[8000]["address"] != "https://dev1-local.pooka.test" || byPort[8000]["pid"] != float64(595) {
		t.Errorf("addresses: %v", byPort)
	}

	fb.SetListeners("dev1", []backend.Port{
		{Port: 22, Address: "0.0.0.0", PID: 519, Process: "sshd"},
		{Port: 3000, Address: "0.0.0.0", PID: 700, Process: "node"},
	})
	seen := map[string][]float64{}
	for n := 0; n < 3; n++ {
		m = readPortMsg(t, ctx, c)
		seen[m["type"].(string)] = append(seen[m["type"].(string)], m["port"].(float64))
	}
	if len(seen["port_opened"]) != 1 || seen["port_opened"][0] != 3000 || len(seen["port_closed"]) != 2 {
		t.Errorf("events: %v", seen)
	}

	second := dialWS(t, ctx, ts, "/v1/sprites/dev1/ports/watch")
	m = readPortMsg(t, ctx, second)
	if m["type"] != "port_list" || len(m["ports"].([]any)) != 2 {
		t.Fatalf("second watcher list: %v", m)
	}
	s.mu.Lock()
	n := len(s.portWatches["dev1"].subs)
	s.mu.Unlock()
	if n != 2 {
		t.Errorf("subscribers: %d", n)
	}

	c.CloseNow()
	second.CloseNow()
	waitFor(t, "loop still running after the last watcher left", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.portWatches) == 0
	})
}

func TestPortsWatchStoppedAndErrors(t *testing.T) {
	fb := backendtest.New()
	s := New(fb, "secret")
	s.PortsPoll = 20 * time.Millisecond
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, body := do(t, ts, "GET", "/v1/sprites/dev2/ports/watch", nil, "secret")
	if resp.StatusCode != 409 || !strings.Contains(string(body), "stopped") {
		t.Errorf("stopped env: %d %s", resp.StatusCode, body)
	}
	resp, _ = do(t, ts, "GET", "/v1/sprites/nope/ports/watch", nil, "secret")
	if resp.StatusCode != 404 {
		t.Errorf("unknown env: %d", resp.StatusCode)
	}

	fb.PortsErr = map[string]error{"dev1": errors.New("ss: boom")}
	c := dialWS(t, ctx, ts, "/v1/sprites/dev1/ports/watch")
	m := readPortMsg(t, ctx, c)
	if m["type"] != "error" || !strings.Contains(m["message"].(string), "boom") {
		t.Fatalf("error message: %v", m)
	}
	if _, _, err := c.Read(ctx); err == nil {
		t.Error("the stream must close after an error")
	}
	waitFor(t, "loop not removed after error", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.portWatches) == 0
	})
}

// A ports watch is a read: it must not count as activity.
func TestPortsWatchIsNotActivity(t *testing.T) {
	if activityPatterns["GET /v1/sprites/{name}/ports/watch"] {
		t.Fatal("ports watch must not be activity")
	}
}
