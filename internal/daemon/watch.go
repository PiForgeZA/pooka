package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// File watch (SPEC 19.4): WebSocket GET /v1/sprites/{name}/fs/watch. The first
// client message names the paths; events stream until the client leaves.

type watchRequest struct {
	Type       string   `json:"type"`
	Paths      []string `json:"paths"`
	Recursive  bool     `json:"recursive"`
	WorkingDir string   `json:"workingDir"`
}

type watchEvent struct {
	Type      string `json:"type"`
	Event     string `json:"event,omitempty"`
	Path      string `json:"path,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	IsDir     bool   `json:"isDir,omitempty"`
	Message   string `json:"message,omitempty"`
}

func (s *Server) fsWatch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	env, err := s.Backend.Get(r.Context(), name)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	if env.Status != "running" {
		writeError(w, http.StatusConflict, name+" is stopped; start it to watch its files")
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var wmu sync.Mutex
	send := func(v watchEvent) error {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	fail := func(msg string) {
		_ = send(watchEvent{Type: "error", Message: msg})
		_ = c.Close(websocket.StatusPolicyViolation, "watch ended")
	}

	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	_, data, err := c.Read(rctx)
	rcancel()
	if err != nil {
		fail("expected a watch message first")
		return
	}
	var req watchRequest
	if json.Unmarshal(data, &req) != nil || req.Type != "watch" || len(req.Paths) == 0 {
		fail(`first message must be {"type":"watch","paths":[...]}`)
		return
	}
	if req.WorkingDir != "" && !path.IsAbs(req.WorkingDir) {
		fail("workingDir must be absolute")
		return
	}
	opts := backend.WatchOptions{Recursive: req.Recursive}
	for _, p := range req.Paths {
		if p == "" {
			fail("paths must not contain an empty entry")
			return
		}
		opts.Paths = append(opts.Paths, resolve(p, req.WorkingDir))
	}
	go func() { // further client messages are ignored; a read error means it left
		for {
			if _, _, err := c.Read(ctx); err != nil {
				cancel()
				return
			}
		}
	}()
	err = s.Backend.WatchFiles(ctx, name, opts, func(ev backend.FileEvent) {
		if err := send(watchEvent{Type: "event", Event: ev.Event, Path: ev.Path, Timestamp: ev.Time.UTC().Format(time.RFC3339Nano), IsDir: ev.IsDir}); err != nil {
			cancel()
		}
	})
	if err != nil && ctx.Err() == nil {
		fail(err.Error())
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}
