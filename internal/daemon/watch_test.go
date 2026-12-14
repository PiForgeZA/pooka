package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/backend/backendtest"
)

func TestFsWatch(t *testing.T) {
	fb := backendtest.New()
	fb.FileEvents = []backend.FileEvent{
		{Event: "create", Path: "/home/pooka/src/a.txt", Time: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)},
		{Event: "delete", Path: "/home/pooka/src/d", IsDir: true, Time: time.Date(2026, 12, 14, 10, 0, 1, 0, time.UTC)},
	}
	s := New(fb, "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := dialWS(t, ctx, ts, "/v1/sprites/dev1/fs/watch")
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"watch","paths":["src","/etc"],"recursive":true,"workingDir":"/home/pooka"}`)); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for len(got) < 2 {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		got = append(got, m)
	}
	if got[0]["type"] != "event" || got[0]["event"] != "create" || got[0]["path"] != "/home/pooka/src/a.txt" || got[0]["timestamp"] != "2026-12-14T10:00:00Z" {
		t.Errorf("event 0: %v", got[0])
	}
	if got[1]["isDir"] != true || got[1]["event"] != "delete" {
		t.Errorf("event 1: %v", got[1])
	}
	c.CloseNow()
	waitFor(t, "watch exec not cancelled after the client left", func() bool {
		fb.Mu().Lock()
		defer fb.Mu().Unlock()
		return fb.WatchEnded
	})
	calls := strings.Join(fb.Calls, "\n")
	if !strings.Contains(calls, "watch dev1 /home/pooka/src /etc recursive=true") {
		t.Errorf("calls: %s", calls)
	}
}

func TestFsWatchErrors(t *testing.T) {
	fb := backendtest.New()
	s := New(fb, "secret")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, body := do(t, ts, "GET", "/v1/sprites/dev2/fs/watch", nil, "secret")
	if resp.StatusCode != 409 || !strings.Contains(string(body), "stopped") {
		t.Errorf("stopped env: %d %s", resp.StatusCode, body)
	}

	c := dialWS(t, ctx, ts, "/v1/sprites/dev1/fs/watch")
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"nope"}`))
	_, data, err := c.Read(ctx)
	if err != nil || !strings.Contains(string(data), `"error"`) {
		t.Fatalf("bad first message: %v %s", err, data)
	}

	for _, bad := range []string{`{"type":"watch","paths":[""]}`, `{"type":"watch","paths":["x"],"workingDir":"src"}`} {
		c = dialWS(t, ctx, ts, "/v1/sprites/dev1/fs/watch")
		_ = c.Write(ctx, websocket.MessageText, []byte(bad))
		_, data, err = c.Read(ctx)
		if err != nil || !strings.Contains(string(data), `"error"`) {
			t.Errorf("%s: %v %s", bad, err, data)
		}
	}

	fb.WatchErr = backend.InvalidError("inotifywait is not installed in the environment; install the inotify-tools package")
	c = dialWS(t, ctx, ts, "/v1/sprites/dev1/fs/watch")
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"watch","paths":["/x"]}`))
	_, data, err = c.Read(ctx)
	if err != nil || !strings.Contains(string(data), "inotify-tools") {
		t.Fatalf("missing tool: %v %s", err, data)
	}
	if activityPatterns["GET /v1/sprites/{name}/fs/watch"] {
		t.Error("a file watch must not be activity")
	}
}
