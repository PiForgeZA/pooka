package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Frame prefixes of the Sprites WebSocket exec protocol. See docs/sprites-api.
const (
	frameStdin    byte = 0x00
	frameStdout   byte = 0x01
	frameStderr   byte = 0x02
	frameExit     byte = 0x03
	frameStdinEOF byte = 0x04
)

// detachKey is Ctrl-\ (FS). In raw mode it arrives as a byte; the client
// leaves a kept session when it sees one.
const detachKey = 0x1c

// Exec runs cmd over the Sprites WebSocket exec protocol. With TTY it puts the local
// terminal in raw mode, forwards window size changes, and restores it on return.
// Root uses the pooka extension route with root=true: the Sprites API has no
// run-as-root option, and sudo would start a new session without the terminal.
// Keep sets max_run_after_disconnect (SPEC 19.2); the session then survives a
// detach and Exec returns a *backend.DetachedError.
func (c *Client) Exec(ctx context.Context, name string, cmd []string, o backend.ExecOptions) (int, error) {
	if len(cmd) == 0 {
		return -1, errors.New("exec: no command")
	}
	if o.PTY != nil {
		return -1, errors.New("exec: PTY mode is for the daemon, not the HTTP client")
	}
	q := url.Values{}
	execPath := spritePath(name, "exec")
	if o.Root {
		execPath = pookaPath(name, "exec")
		q.Set("root", "true")
	}
	for _, a := range cmd {
		q.Add("cmd", a)
	}
	q.Set("path", cmd[0])
	if o.TTY {
		q.Set("tty", "true")
		if term := os.Getenv("TERM"); term != "" {
			q.Add("env", "TERM="+term)
		}
	}
	for _, e := range o.Env {
		q.Add("env", e)
	}
	if o.Dir != "" {
		q.Set("dir", o.Dir)
	}
	if o.Keep > 0 {
		// Whole seconds, rounded up: a value under 1 s must not become 0, which
		// would end the process on disconnect while the client thinks it kept it.
		q.Set("max_run_after_disconnect", strconv.Itoa(int((o.Keep+time.Second-1)/time.Second)))
	}
	q.Set("stdin", strconv.FormatBool(o.Stdin != nil || o.TTY))
	return c.runWS(ctx, execPath, q, o, o.Keep > 0, false, cmd[0])
}

// Attach joins an existing session (SPEC 19.2). With TTY the local terminal is
// used; it goes raw only when the session itself has a TTY, which session_info
// tells. A TTY attach can detach again with Ctrl-\.
func (c *Client) Attach(ctx context.Context, name, id string, o backend.ExecOptions) (int, error) {
	return c.runWS(ctx, spritePath(name, "exec", url.PathEscape(id)), url.Values{}, o, true, true, "attach "+id)
}

// runWS dials the exec WebSocket and relays until the process exits or the
// client detaches. detachable allows Ctrl-\ in a TTY and turns any context
// end, Ctrl-C included, into a DetachedError: the daemon keeps the process.
// With rawOnInfo the terminal goes raw only if session_info says tty.
func (c *Client) runWS(ctx context.Context, p string, q url.Values, o backend.ExecOptions, detachable, rawOnInfo bool, what string) (int, error) {
	stdin, stdout, stderr := o.Stdin, o.Stdout, o.Stderr
	var t terminal
	if o.TTY {
		t = c.term
		if t == nil {
			t = stdTerminal{}
		}
		stdin, stdout, stderr = t.in(), t.out(), t.out()
		rows, cols := t.size()
		q.Set("rows", strconv.Itoa(int(rows)))
		q.Set("cols", strconv.Itoa(int(cols)))
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	wsURL := c.URL + p + "?" + q.Encode()
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: c.headers()})
	if c.Debug != nil {
		status := "error"
		if resp != nil {
			status = strconv.Itoa(resp.StatusCode)
		}
		fmt.Fprintf(c.Debug, "[daemon ws %s] exec %s\n", status, what)
	}
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return -1, c.statusError(resp)
		}
		return -1, c.reachError(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)

	var restore func()
	if t != nil && !rawOnInfo {
		if restore, err = t.makeRaw(); err != nil {
			return -1, err
		}
	}
	defer func() {
		if restore != nil {
			restore()
		}
	}()

	// Every writer on the socket goes through one mutex.
	var wmu sync.Mutex
	write := func(typ websocket.MessageType, b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return conn.Write(ctx, typ, b)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The session id arrives in session_info; a detach reports it.
	var sidMu sync.Mutex
	var sessionID string

	if stdin != nil {
		var onKey func()
		if detachable && o.TTY {
			onKey = cancel // Ctrl-\ ends the relay; the daemon keeps the process
		}
		go pumpStdin(ctx, stdin, write, onKey)
	}
	if t != nil {
		go func() {
			for range t.resizes(ctx) {
				rows, cols := t.size()
				b, _ := json.Marshal(map[string]any{"type": "resize", "rows": rows, "cols": cols})
				_ = write(websocket.MessageText, b)
			}
		}()
	}

	code := -1
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			if code >= 0 {
				return code, nil
			}
			if ctx.Err() != nil {
				if detachable {
					sidMu.Lock()
					id := sessionID
					sidMu.Unlock()
					return -1, &backend.DetachedError{SessionID: id}
				}
				return -1, ctx.Err()
			}
			return -1, fmt.Errorf("connection to pookad closed before the command finished: %w", err)
		}
		switch typ {
		case websocket.MessageBinary:
			if len(data) == 0 {
				continue
			}
			switch data[0] {
			case frameStdout:
				_, _ = stdout.Write(data[1:])
			case frameStderr:
				_, _ = stderr.Write(data[1:])
			case frameExit:
				if len(data) > 1 {
					code = int(data[1])
				}
			}
		case websocket.MessageText:
			var msg struct {
				Type      string `json:"type"`
				ExitCode  int    `json:"exit_code"`
				SessionID string `json:"session_id"`
				TTY       bool   `json:"tty"`
			}
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "session_info":
				sidMu.Lock()
				sessionID = msg.SessionID
				sidMu.Unlock()
				if t != nil && rawOnInfo && msg.TTY && restore == nil {
					if restore, err = t.makeRaw(); err != nil {
						return -1, err
					}
				}
			case "exit":
				if code < 0 {
					code = msg.ExitCode
				}
				return code, nil
			}
		}
	}
}

// pumpStdin forwards stdin as frames and sends the EOF frame when the reader ends.
// With onKey set, a detach key in the input calls it and ends the pump; bytes
// before the key are still sent, bytes after it in the same read are not. A read on a terminal cannot be interrupted;
// the goroutine then ends with the process, after the command has already
// finished.
func pumpStdin(ctx context.Context, r io.Reader, write func(websocket.MessageType, []byte) error, onKey func()) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf[1:])
		if n > 0 {
			chunk := buf[1 : 1+n]
			if onKey != nil {
				if i := bytes.IndexByte(chunk, detachKey); i >= 0 {
					if i > 0 {
						_ = write(websocket.MessageBinary, append([]byte{frameStdin}, chunk[:i]...))
					}
					onKey()
					return
				}
			}
			buf[0] = frameStdin
			if werr := write(websocket.MessageBinary, buf[:1+n]); werr != nil {
				return
			}
		}
		if err != nil || ctx.Err() != nil {
			_ = write(websocket.MessageBinary, []byte{frameStdinEOF})
			return
		}
	}
}

// Sessions lists the exec sessions of an environment (SPEC 19.2).
func (c *Client) Sessions(ctx context.Context, name string) ([]backend.Session, error) {
	var out struct {
		Sessions []struct {
			ID       string `json:"id"`
			Created  string `json:"created"`
			Command  string `json:"command"`
			Workdir  string `json:"workdir"`
			TTY      bool   `json:"tty"`
			IsActive bool   `json:"is_active"`
		} `json:"sessions"`
	}
	if err := c.doJSON(ctx, http.MethodGet, spritePath(name, "exec"), nil, nil, &out); err != nil {
		return nil, err
	}
	res := make([]backend.Session, 0, len(out.Sessions))
	for _, s := range out.Sessions {
		created, _ := time.Parse(time.RFC3339, s.Created)
		res = append(res, backend.Session{ID: s.ID, Command: s.Command, Workdir: s.Workdir, TTY: s.TTY, Active: s.IsActive, Created: created})
	}
	return res, nil
}

// KillSession ends a session's process.
func (c *Client) KillSession(ctx context.Context, name, id string) error {
	resp, err := c.do(ctx, http.MethodPost, spritePath(name, "exec", url.PathEscape(id), "kill"), nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
