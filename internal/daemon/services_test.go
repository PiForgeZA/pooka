package daemon

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
)

// Phase 4 slice 1: services (SPEC 19.1).

func TestServicesLifecycle(t *testing.T) {
	ts, fb := newTestServer(t)

	// Empty list.
	resp, b := do(t, ts, "GET", "/v1/sprites/dev1/services", nil, "secret")
	if resp.StatusCode != 200 || strings.TrimSpace(string(b)) != "[]" {
		t.Fatalf("empty list: %d %s", resp.StatusCode, b)
	}

	// Create with the Sprites request shape and a duration.
	body := `{"cmd":"python","args":["-m","http.server","8000"],"env":{"PORT":"8000"},"dir":"/srv","needs":[],"http_port":8000}`
	resp, b = do(t, ts, "PUT", "/v1/sprites/dev1/services/web?duration=2", strings.NewReader(body), "secret")
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d %s", resp.StatusCode, b)
	}
	var sr serviceResponse
	json.Unmarshal(b, &sr)
	if sr.Name != "web" || sr.Cmd != "python" || len(sr.Args) != 3 || sr.HTTPPort == nil || *sr.HTTPPort != 8000 || sr.Env["PORT"] != "8000" || sr.Dir != "/srv" {
		t.Errorf("put response: %+v", sr)
	}
	if sr.State == nil || sr.State.Status != "running" || sr.State.PID != 100 || sr.State.StartedAt != "2026-11-19T08:00:00Z" || sr.State.Name != "web" {
		t.Errorf("state: %+v", sr.State)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "putservice dev1 web wait=2s") {
		t.Errorf("backend calls: %v", fb.Calls)
	}
	if fb.Envs["dev1"].HTTPPort == nil || *fb.Envs["dev1"].HTTPPort != 8000 {
		t.Error("http_port not stored on the environment")
	}
	// The sprite now reports the port under pooka.
	_, b = do(t, ts, "GET", "/v1/sprites/dev1", nil, "secret")
	var sp spriteResponse
	json.Unmarshal(b, &sp)
	if sp.Pooka == nil || sp.Pooka.HTTPPort == nil || *sp.Pooka.HTTPPort != 8000 {
		t.Errorf("sprite http_port: %+v", sp.Pooka)
	}

	// A second http_port is a conflict; a bad body is 400; a bad name is 400.
	if resp, b := do(t, ts, "PUT", "/v1/sprites/dev1/services/api", strings.NewReader(`{"cmd":"x","args":[],"needs":[],"http_port":3000}`), "secret"); resp.StatusCode != 409 || !strings.Contains(string(b), "HTTP port") {
		t.Errorf("port conflict: %d %s", resp.StatusCode, b)
	}
	if resp, _ := do(t, ts, "PUT", "/v1/sprites/dev1/services/api", strings.NewReader(`{"args":[]}`), "secret"); resp.StatusCode != 400 {
		t.Errorf("no cmd: %d", resp.StatusCode)
	}
	if resp, _ := do(t, ts, "PUT", "/v1/sprites/dev1/services/Bad_Name", strings.NewReader(`{"cmd":"x"}`), "secret"); resp.StatusCode != 400 {
		t.Errorf("bad name: %d", resp.StatusCode)
	}
	if resp, _ := do(t, ts, "PUT", "/v1/sprites/dev1/services/api?duration=x", strings.NewReader(`{"cmd":"x"}`), "secret"); resp.StatusCode != 400 {
		t.Errorf("bad duration: %d", resp.StatusCode)
	}
	if resp, _ := do(t, ts, "PUT", "/v1/sprites/nope/services/web", strings.NewReader(`{"cmd":"x"}`), "secret"); resp.StatusCode != 404 {
		t.Errorf("missing env: %d", resp.StatusCode)
	}

	// List and get.
	resp, b = do(t, ts, "GET", "/v1/sprites/dev1/services", nil, "secret")
	var list []serviceResponse
	json.Unmarshal(b, &list)
	if resp.StatusCode != 200 || len(list) != 1 || list[0].Name != "web" || list[0].Needs == nil {
		t.Errorf("list: %d %s", resp.StatusCode, b)
	}
	if resp, _ := do(t, ts, "GET", "/v1/sprites/dev1/services/web", nil, "secret"); resp.StatusCode != 200 {
		t.Errorf("get: %d", resp.StatusCode)
	}
	if resp, _ := do(t, ts, "GET", "/v1/sprites/dev1/services/nope", nil, "secret"); resp.StatusCode != 404 {
		t.Errorf("get missing: %d", resp.StatusCode)
	}

	// Stop streams stopping, stopped, complete.
	resp, b = do(t, ts, "POST", "/v1/sprites/dev1/services/web/stop", nil, "secret")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("stop: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if types := eventTypes(b); strings.Join(types, ",") != "stopping,stopped,complete" {
		t.Errorf("stop events: %v\n%s", types, b)
	}
	if !strings.Contains(string(b), `"exit_code":0`) {
		t.Errorf("stopped exit code: %s", b)
	}
	if fb.Svcs["dev1"][0].State.Status != "stopped" {
		t.Error("not stopped in the backend")
	}
	// Start streams started, the new log lines for `duration`, complete. The
	// fake streams nothing with SinceNow, so only the frame events appear.
	_, b = do(t, ts, "POST", "/v1/sprites/dev1/services/web/start?duration=0", nil, "secret")
	if types := eventTypes(b); strings.Join(types, ",") != "started,complete" {
		t.Errorf("start events: %v", types)
	}
	_, b = do(t, ts, "POST", "/v1/sprites/dev1/services/web/restart?duration=0", nil, "secret")
	if types := eventTypes(b); strings.Join(types, ",") != "stopping,stopped,started,complete" {
		t.Errorf("restart events: %v", types)
	}
	if resp, b := do(t, ts, "POST", "/v1/sprites/dev1/services/nope/start?duration=0", nil, "secret"); resp.StatusCode != 200 || !strings.Contains(string(b), `"type":"error"`) {
		t.Errorf("start missing: %d %s", resp.StatusCode, b)
	}

	// Signal, a pooka extension, answers the service.
	resp, b = do(t, ts, "POST", "/pooka/v1/sprites/dev1/services/web/signal", strings.NewReader(`{"signal":"HUP"}`), "secret")
	if resp.StatusCode != 200 || !strings.Contains(strings.Join(fb.Calls, "\n"), "service signal dev1 web HUP") {
		t.Errorf("signal: %d %s %v", resp.StatusCode, b, fb.Calls)
	}
	if resp, _ := do(t, ts, "POST", "/pooka/v1/sprites/dev1/services/web/signal", strings.NewReader(`{"signal":"rm -rf /"}`), "secret"); resp.StatusCode != 400 {
		t.Errorf("bad signal: %d", resp.StatusCode)
	}

	// Logs: ndjson lines then complete.
	resp, b = do(t, ts, "GET", "/v1/sprites/dev1/services/web/logs?lines=1", nil, "secret")
	if resp.StatusCode != 200 {
		t.Fatalf("logs: %d %s", resp.StatusCode, b)
	}
	if types := eventTypes(b); strings.Join(types, ",") != "stderr,complete" {
		t.Errorf("log events: %v\n%s", types, b)
	}
	wantTS := strconv.FormatInt(time.Date(2026, 11, 19, 8, 0, 1, 0, time.UTC).UnixMilli(), 10)
	if !strings.Contains(string(b), `"data":"warning\n"`) || !strings.Contains(string(b), `"timestamp":`+wantTS) {
		t.Errorf("log line: %s", b)
	}
	do(t, ts, "GET", "/v1/sprites/dev1/services/web/logs?lines=0&duration=1", nil, "secret")
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "logs dev1 web lines=0 follow=1s sincenow=true") {
		t.Errorf("lines=0 must mean since now: %q", fb.Calls)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "logs dev1 web lines=1 follow=0s sincenow=false") {
		t.Errorf("log options: %v", fb.Calls)
	}
	if resp, _ := do(t, ts, "GET", "/v1/sprites/dev1/services/web/logs?duration=-1", nil, "secret"); resp.StatusCode != 400 {
		t.Errorf("bad duration: %d", resp.StatusCode)
	}

	// Delete, a pooka extension.
	if resp, _ := do(t, ts, "DELETE", "/pooka/v1/sprites/dev1/services/web", nil, "secret"); resp.StatusCode != 204 {
		t.Errorf("delete: %d", resp.StatusCode)
	}
	if resp, _ := do(t, ts, "DELETE", "/pooka/v1/sprites/dev1/services/web", nil, "secret"); resp.StatusCode != 404 {
		t.Errorf("delete again: %d", resp.StatusCode)
	}
	if n := len(fb.Svcs["dev1"]); n != 0 {
		t.Errorf("%d services left", n)
	}
}

func eventTypes(ndjson []byte) []string {
	var types []string
	for _, l := range strings.Split(strings.TrimSpace(string(ndjson)), "\n") {
		var ev struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(l), &ev) == nil {
			types = append(types, ev.Type)
		}
	}
	return types
}

func TestServiceRequestsAreActivity(t *testing.T) {
	fb := backendtest.New()
	s := New(fb, "secret")
	start := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	now := &start
	s.Now = func() time.Time { return *now }
	s.started = start
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	cases := []struct {
		method, path, body string
		activity           bool
	}{
		{"PUT", "/v1/sprites/dev1/services/web", `{"cmd":"x"}`, true},
		{"GET", "/v1/sprites/dev1/services", "", false},
		{"GET", "/v1/sprites/dev1/services/web", "", false},
		{"GET", "/v1/sprites/dev1/services/web/logs", "", false},
		{"POST", "/v1/sprites/dev1/services/web/restart?duration=0", "", true},
		{"POST", "/v1/sprites/dev1/services/web/stop", "", true},
		{"POST", "/pooka/v1/sprites/dev1/services/web/signal", `{}`, true},
		{"DELETE", "/pooka/v1/sprites/dev1/services/web", "", true},
	}
	for _, c := range cases {
		*now = now.Add(time.Minute)
		var body *strings.Reader
		if c.body != "" {
			body = strings.NewReader(c.body)
		}
		if body != nil {
			do(t, ts, c.method, c.path, body, "secret")
		} else {
			do(t, ts, c.method, c.path, nil, "secret")
		}
		got := s.lastActivity(backend.Env{Name: "dev1"}).Equal(*now)
		if got != c.activity {
			t.Errorf("%s %s: activity %v, want %v", c.method, c.path, got, c.activity)
		}
	}
}
