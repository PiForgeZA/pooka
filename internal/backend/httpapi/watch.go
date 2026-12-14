package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// WatchFiles streams file events from the daemon's fs/watch WebSocket (SPEC
// 19.4) until ctx ends, which is a normal end.
func (c *Client) WatchFiles(ctx context.Context, name string, opts backend.WatchOptions, fn func(backend.FileEvent)) error {
	if len(opts.Paths) == 0 {
		return backend.InvalidError("watch: no paths given")
	}
	wsURL := c.URL + spritePath(name, "fs", "watch")
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: c.headers()})
	if c.Debug != nil {
		status := "error"
		if resp != nil {
			status = strconv.Itoa(resp.StatusCode)
		}
		fmt.Fprintf(c.Debug, "[daemon ws %s] fs/watch %s\n", status, name)
	}
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return c.statusError(resp)
		}
		return c.reachError(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)
	first, _ := json.Marshal(map[string]any{"type": "watch", "paths": opts.Paths, "recursive": opts.Recursive})
	if err := conn.Write(ctx, websocket.MessageText, first); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil || websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return fmt.Errorf("file watch ended: %w", err)
		}
		var m struct {
			Type      string `json:"type"`
			Event     string `json:"event"`
			Path      string `json:"path"`
			Timestamp string `json:"timestamp"`
			IsDir     bool   `json:"isDir"`
			Message   string `json:"message"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "event":
			ts, _ := time.Parse(time.RFC3339Nano, m.Timestamp)
			fn(backend.FileEvent{Event: m.Event, Path: m.Path, Time: ts, IsDir: m.IsDir})
		case "error":
			return errors.New(m.Message)
		}
	}
}
