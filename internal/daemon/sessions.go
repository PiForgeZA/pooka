package daemon

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/host"
)

// Exec sessions (SPEC 19.2). A session owns one process inside an environment.
// Clients attach to it over WebSocket; the first one is the owner. With
// max_run_after_disconnect above zero the process outlives its clients for that
// long, with its PTY and the last bufferLimit bytes of output kept for replay.

const (
	// bufferLimit bounds the replay buffer of one session.
	bufferLimit = 1 << 20
	// activeWindow is how long after the last output a detached session still
	// counts as active in the session list.
	activeWindow = 10 * time.Second
	// writeTimeout bounds one write to a client. A peer that stops reading is
	// dropped instead of stalling the process and the other clients.
	writeTimeout = 10 * time.Second
)

// session is one running exec, kept for listing, killing and attaching.
type session struct {
	ID      string
	Env     string
	Command string
	Workdir string
	TTY     bool
	Created time.Time
	Keep    time.Duration // max_run_after_disconnect; 0 ends the process on disconnect
	cancel  context.CancelFunc

	mu         sync.Mutex
	clients    map[*sessionClient]struct{}
	frames     [][]byte // replay buffer: prefixed binary frames, oldest first
	frameBytes int
	stdin      *io.PipeWriter
	resize     chan host.Winsize
	lastOutput time.Time
	timer      *time.Timer // runs while no client is attached and Keep > 0
	bound      bool        // an HTTP POST exec: lives exactly as long as its request
	ended      bool
	exitCode   int
}

// sessionClient is one WebSocket attached to a session. Until the replay is
// done, live frames queue in pending so the client sees them in order after the
// replay and never between session_info and the replay.
type sessionClient struct {
	c  *websocket.Conn
	mu sync.Mutex
	// ready is set once session_info and the replay went out.
	ready   bool
	pending [][]byte
	// exitCode holds an exit that arrived before the client was ready.
	exitCode *int
}

// write sends one message with a deadline. On failure the socket is closed, so
// the client's reader returns and detaches it.
func (cl *sessionClient) write(typ websocket.MessageType, b []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	if err := cl.c.Write(ctx, typ, b); err != nil {
		cl.c.CloseNow()
		return err
	}
	return nil
}

// send delivers a live binary frame, or queues it while the replay runs.
func (cl *sessionClient) send(frame []byte) {
	cl.mu.Lock()
	if !cl.ready {
		cl.pending = append(cl.pending, frame)
		cl.mu.Unlock()
		return
	}
	cl.mu.Unlock()
	_ = cl.write(websocket.MessageBinary, frame)
}

// flush writes the queued frames and marks the client ready. An exit that
// arrived meanwhile goes out last.
func (cl *sessionClient) flush() error {
	cl.mu.Lock()
	for _, f := range cl.pending {
		if err := cl.write(websocket.MessageBinary, f); err != nil {
			cl.mu.Unlock()
			return err
		}
	}
	cl.pending = nil
	cl.ready = true
	code := cl.exitCode
	cl.mu.Unlock()
	if code != nil {
		cl.exit(*code)
	}
	return nil
}

// finished delivers the exit now, or after the replay when the client is not
// ready yet.
func (cl *sessionClient) finished(code int) {
	cl.mu.Lock()
	if !cl.ready {
		cl.exitCode = &code
		cl.mu.Unlock()
		return
	}
	cl.mu.Unlock()
	cl.exit(code)
}

// exit tells one client the process ended and closes its socket normally.
func (cl *sessionClient) exit(code int) {
	_ = cl.write(websocket.MessageBinary, []byte{frameExit, byte(code)})
	b, _ := json.Marshal(map[string]any{"type": "exit", "exit_code": code})
	_ = cl.write(websocket.MessageText, b)
	_ = cl.c.Close(websocket.StatusNormalClosure, "")
}

// output records a process frame and fans it out to every attached client.
func (ss *session) output(kind byte, p []byte) {
	frame := make([]byte, 1+len(p))
	frame[0] = kind
	copy(frame[1:], p)
	ss.mu.Lock()
	ss.frames = append(ss.frames, frame)
	ss.frameBytes += len(frame)
	for ss.frameBytes > bufferLimit && len(ss.frames) > 0 {
		ss.frameBytes -= len(ss.frames[0])
		ss.frames[0] = nil
		ss.frames = ss.frames[1:]
	}
	ss.lastOutput = time.Now()
	clients := make([]*sessionClient, 0, len(ss.clients))
	for cl := range ss.clients {
		clients = append(clients, cl)
	}
	ss.mu.Unlock()
	for _, cl := range clients {
		cl.send(frame)
	}
}

func (ss *session) streamWriter(kind byte) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		ss.output(kind, p)
		return len(p), nil
	})
}

// attach adds a client and stops the disconnect timer, then sends session_info
// and the replay outside the session lock. Live frames that arrive meanwhile
// queue on the client and follow the replay. A session that already ended gets
// its exit right after the replay.
func (ss *session) attach(cl *sessionClient, info any) error {
	ss.mu.Lock()
	if ss.timer != nil {
		ss.timer.Stop()
		ss.timer = nil
	}
	ss.clients[cl] = struct{}{}
	replay := make([][]byte, len(ss.frames))
	copy(replay, ss.frames)
	ended, code := ss.ended, ss.exitCode
	ss.mu.Unlock()

	b, _ := json.Marshal(info)
	if err := cl.write(websocket.MessageText, b); err != nil {
		return err
	}
	for _, f := range replay {
		if err := cl.write(websocket.MessageBinary, f); err != nil {
			return err
		}
	}
	if err := cl.flush(); err != nil {
		return err
	}
	if ended {
		cl.exit(code)
	}
	return nil
}

// detach removes a client. When none is left, the process ends at once with
// Keep 0, or when Keep runs out.
func (ss *session) detach(cl *sessionClient) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	delete(ss.clients, cl)
	if len(ss.clients) > 0 || ss.ended {
		return
	}
	if ss.Keep <= 0 {
		ss.cancel()
		return
	}
	ss.timer = time.AfterFunc(ss.Keep, ss.cancel)
}

// finish records the exit, tells every attached client, and closes their
// sockets. A client that attaches later learns the exit from attach.
func (ss *session) finish(code int) {
	ss.mu.Lock()
	ss.ended = true
	ss.exitCode = code
	if ss.timer != nil {
		ss.timer.Stop()
	}
	clients := make([]*sessionClient, 0, len(ss.clients))
	for cl := range ss.clients {
		clients = append(clients, cl)
	}
	ss.mu.Unlock()
	for _, cl := range clients {
		cl.finished(code)
	}
}

// active reports is_active for the session list: a request-bound exec while it
// runs, a client attached, or output in the last activeWindow.
func (ss *session) active() bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.bound || len(ss.clients) > 0 || time.Since(ss.lastOutput) < activeWindow
}

// startSession registers the session and runs the process in its own goroutine.
// The process context is detached from any request: clients come and go.
func (s *Server) startSession(name string, p execParams) *session {
	ctx, cancel := context.WithCancel(context.Background())
	ss := s.addSession(name, p, cancel)
	stdinR, stdinW := io.Pipe()
	ss.stdin = stdinW
	ss.resize = make(chan host.Winsize, 4)
	opts := backend.ExecOptions{Stdout: ss.streamWriter(frameStdout), Stderr: ss.streamWriter(frameStderr), Env: p.env, Dir: p.dir, Root: p.root}
	if p.stdin || p.tty {
		opts.Stdin = stdinR
	}
	if p.tty {
		opts.PTY = &host.PTY{Size: p.size, Resize: ss.resize}
	}
	go func() {
		defer s.endSession(ss.ID)
		code, err := s.Backend.Exec(ctx, name, p.cmd, opts)
		if err != nil {
			ss.output(frameStderr, []byte(err.Error()+"\n"))
			code = 1
		}
		if code < 0 || code > 255 {
			code = 255
		}
		_ = stdinR.Close()
		ss.finish(code)
	}()
	return ss
}

// serveClient runs one WebSocket on a session until the socket closes or the
// process ends. It sends session_info, replays the buffer for a late client,
// and forwards stdin, stdin EOF and resize to the process.
func (s *Server) serveClient(ctx context.Context, c *websocket.Conn, ss *session, owner bool, size host.Winsize) {
	cl := &sessionClient{c: c}
	info := map[string]any{"type": "session_info", "session_id": ss.ID, "command": ss.Command, "created": ss.Created.Unix(), "cols": size.Cols, "rows": size.Rows, "is_owner": owner, "tty": ss.TTY}
	defer ss.detach(cl)
	if err := ss.attach(cl, info); err != nil {
		return
	}
	if !owner && ss.TTY {
		// A new terminal size: tell the process so it redraws.
		select {
		case ss.resize <- size:
		default:
		}
	}
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if len(data) == 0 {
				continue
			}
			switch data[0] {
			case frameStdin:
				_, _ = ss.stdin.Write(data[1:]) // fails once stdin is closed; drop it
			case frameStdinEOF:
				_ = ss.stdin.Close()
			}
		case websocket.MessageText:
			var msg struct {
				Type string `json:"type"`
				Cols uint16 `json:"cols"`
				Rows uint16 `json:"rows"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "resize" {
				select {
				case ss.resize <- host.Winsize{Rows: msg.Rows, Cols: msg.Cols}:
				default:
				}
			}
		}
	}
}
