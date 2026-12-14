package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/host"
)

// Frame prefixes of the Sprites WebSocket exec protocol.
const (
	frameStdin    byte = 0x00
	frameStdout   byte = 0x01
	frameStderr   byte = 0x02
	frameExit     byte = 0x03
	frameStdinEOF byte = 0x04
)

// consoleCmd is what the official CLI runs for `sprite console`. pooka maps it to a
// login shell.
const consoleCmd = "/.sprite/bin/sprite-console"

const maxPostBody = 10 << 20

type execParams struct {
	cmd   []string
	stdin bool
	tty   bool
	root  bool // only through the /pooka/v1 exec route
	env   []string
	dir   string
	size  host.Winsize
	keep  time.Duration // max_run_after_disconnect (SPEC 19.2)
}

func parseExecParams(r *http.Request) (execParams, error) {
	q := r.URL.Query()
	p := execParams{cmd: q["cmd"], env: q["env"], dir: q.Get("dir"), size: host.Winsize{Rows: 24, Cols: 80}}
	if rows, err := strconv.Atoi(q.Get("rows")); err == nil && rows > 0 && rows < 65536 {
		p.size.Rows = uint16(rows)
	}
	if cols, err := strconv.Atoi(q.Get("cols")); err == nil && cols > 0 && cols < 65536 {
		p.size.Cols = uint16(cols)
	}
	if len(p.cmd) == 0 {
		if path := q.Get("path"); path != "" {
			p.cmd = []string{path}
		} else {
			return p, errors.New("cmd query parameter is required")
		}
	}
	if p.cmd[0] == consoleCmd {
		p.cmd = []string{"bash", "-l"}
	}
	p.stdin = q.Get("stdin") == "true"
	p.tty = q.Get("tty") == "true"
	if v := q.Get("max_run_after_disconnect"); v != "" {
		secs, err := strconv.Atoi(v)
		if err != nil || secs < 0 {
			return p, errors.New("max_run_after_disconnect must be a number of seconds")
		}
		p.keep = time.Duration(secs) * time.Second
	}
	// root is a pooka extension: honoured only on the /pooka/v1 route so the
	// Sprites endpoint keeps the spec's meaning (ADR 0005).
	p.root = strings.HasPrefix(r.URL.Path, "/pooka/") && q.Get("root") == "true"
	return p, nil
}

func (s *Server) addSession(name string, p execParams, cancel context.CancelFunc) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	ss := &session{ID: strconv.Itoa(s.nextID), Env: name, Command: strings.Join(p.cmd, " "), Workdir: p.dir, TTY: p.tty, Created: time.Now(), Keep: p.keep, cancel: cancel, clients: map[*sessionClient]struct{}{}, lastOutput: time.Now()}
	s.sessions[ss.ID] = ss
	s.touchLocked(name)
	return ss
}

func (s *Server) endSession(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss, ok := s.sessions[id]; ok {
		s.touchLocked(ss.Env) // the idle clock starts when the session ends
	}
	delete(s.sessions, id)
}

func (s *Server) dropSessions(env string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, ss := range s.sessions {
		if ss.Env == env {
			ss.cancel()
			delete(s.sessions, id)
		}
	}
}

// execGet serves the WebSocket exec when the client asks for an upgrade, and the
// JSON session list otherwise. Both live on the same path in the Sprites API.
func (s *Server) execGet(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.execWS(w, r)
		return
	}
	name := r.PathValue("name")
	s.mu.Lock()
	type sessionJSON struct {
		ID             string  `json:"id"`
		Created        string  `json:"created"`
		Command        string  `json:"command"`
		Workdir        string  `json:"workdir"`
		TTY            bool    `json:"tty"`
		BytesPerSecond float64 `json:"bytes_per_second"`
		IsActive       bool    `json:"is_active"`
		LastActivity   *string `json:"last_activity"`
	}
	out := []sessionJSON{}
	for _, ss := range s.sessions {
		if ss.Env != name {
			continue
		}
		ss.mu.Lock()
		last := ss.lastOutput.UTC().Format(time.RFC3339)
		ss.mu.Unlock()
		out = append(out, sessionJSON{ID: ss.ID, Created: ss.Created.UTC().Format(time.RFC3339), Command: ss.Command, Workdir: ss.Workdir, TTY: ss.TTY, IsActive: ss.active(), LastActivity: &last})
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "count": len(out)})
}

func (s *Server) killSession(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ss, ok := s.sessions[r.PathValue("id")]
	s.mu.Unlock()
	if !ok || ss.Env != r.PathValue("name") {
		writeError(w, http.StatusNotFound, errNoSession.Error())
		return
	}
	ss.cancel()
	st := newStreamer(w)
	st.send(streamEvent{Type: "killed", Data: "session " + ss.ID + " killed"})
}

// execPost runs a command without a TTY. The response body carries the same
// one-byte-prefixed frames as the WebSocket protocol, one frame per HTTP chunk,
// ending with an exit frame. That is what the official CLI's --http-post expects.
func (s *Server) execPost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, err := parseExecParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.Backend.Get(r.Context(), name); err != nil {
		writeBackendError(w, err)
		return
	}
	var stdin io.Reader
	if p.stdin {
		stdin = http.MaxBytesReader(w, r.Body, maxPostBody)
	}
	ctx, cancel := context.WithCancel(r.Context())
	ss := s.addSession(name, p, cancel)
	ss.bound = true // lives as long as this request; always active meanwhile
	defer s.endSession(ss.ID)

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fw := &frameWriter{w: w}
	code, err := s.Backend.Exec(ctx, name, p.cmd, backend.ExecOptions{Stdin: stdin, Stdout: fw.stream(frameStdout), Stderr: fw.stream(frameStderr), Env: p.env, Dir: p.dir, Root: p.root})
	if err != nil {
		fw.write(frameStderr, []byte(err.Error()+"\n"))
		code = 1
	}
	if code < 0 || code > 255 {
		code = 255
	}
	fw.write(frameExit, []byte{byte(code)})
}

// frameWriter writes prefixed frames to an HTTP response, flushing each one so it
// travels as its own chunk.
type frameWriter struct {
	mu sync.Mutex
	w  http.ResponseWriter
}

func (fw *frameWriter) write(kind byte, p []byte) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	buf := make([]byte, 1+len(p))
	buf[0] = kind
	copy(buf[1:], p)
	_, _ = fw.w.Write(buf)
	if f, ok := fw.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (fw *frameWriter) stream(kind byte) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		fw.write(kind, p)
		return len(p), nil
	})
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// execWS starts a session and serves its owner. With `?id=` it attaches to an
// existing session instead; the official CLI's reconnectable mode uses that
// form, the Sprites path form is `exec/{id}`.
func (s *Server) execWS(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if id := r.URL.Query().Get("id"); id != "" {
		s.attachWS(w, r, name, id)
		return
	}
	p, err := parseExecParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.Backend.Get(r.Context(), name); err != nil {
		writeBackendError(w, err)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(16 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ss := s.startSession(name, p)
	s.serveClient(ctx, c, ss, true, p.size)
}

// execAttach serves `GET /v1/sprites/{name}/exec/{id}` as a WebSocket attach.
func (s *Server) execAttach(w http.ResponseWriter, r *http.Request) {
	s.attachWS(w, r, r.PathValue("name"), r.PathValue("id"))
}

func (s *Server) attachWS(w http.ResponseWriter, r *http.Request, name, id string) {
	s.mu.Lock()
	ss, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok || ss.Env != name {
		writeError(w, http.StatusNotFound, errNoSession.Error())
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeError(w, http.StatusBadRequest, "attach needs a WebSocket upgrade")
		return
	}
	q := r.URL.Query()
	size := host.Winsize{Rows: 24, Cols: 80}
	if rows, err := strconv.Atoi(q.Get("rows")); err == nil && rows > 0 && rows < 65536 {
		size.Rows = uint16(rows)
	}
	if cols, err := strconv.Atoi(q.Get("cols")); err == nil && cols > 0 && cols < 65536 {
		size.Cols = uint16(cols)
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(16 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Touch(name)
	s.serveClient(ctx, c, ss, false, size)
}
