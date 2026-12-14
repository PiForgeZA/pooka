package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Services: the Sprites services endpoints (SPEC 19.1), backed by systemd units
// inside the environment. Delete and signal are pooka extensions.

// serviceResponse mirrors the Sprites ServiceResponse, plus env and dir from the
// request shape.
type serviceResponse struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env,omitempty"`
	Dir      string            `json:"dir,omitempty"`
	HTTPPort *int              `json:"http_port"`
	Needs    []string          `json:"needs"`
	State    *serviceState     `json:"state"`
}

type serviceState struct {
	Name      string `json:"name"`
	PID       int    `json:"pid,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
}

// serviceRequest is the body of PUT .../services/{svc}: the Sprites ServiceRequest.
type serviceRequest struct {
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Dir      string            `json:"dir"`
	Needs    []string          `json:"needs"`
	HTTPPort *int              `json:"http_port"`
}

func toService(s backend.Service) serviceResponse {
	r := serviceResponse{Name: s.Name, Cmd: s.Cmd, Args: s.Args, Env: s.Env, Dir: s.Dir, Needs: s.Needs}
	if r.Args == nil {
		r.Args = []string{}
	}
	if r.Needs == nil {
		r.Needs = []string{}
	}
	if s.HTTPPort != 0 {
		p := s.HTTPPort
		r.HTTPPort = &p
	}
	st := &serviceState{Name: s.Name, Status: s.State.Status, PID: s.State.PID, Error: s.State.Error}
	if !s.State.StartedAt.IsZero() {
		st.StartedAt = s.State.StartedAt.UTC().Format(time.RFC3339)
	}
	r.State = st
	return r
}

func (s *Server) serviceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/sprites/{name}/services", s.listServices)
	mux.HandleFunc("GET /v1/sprites/{name}/services/{svc}", s.getService)
	mux.HandleFunc("PUT /v1/sprites/{name}/services/{svc}", s.putService)
	mux.HandleFunc("POST /v1/sprites/{name}/services/{svc}/start", s.startService)
	mux.HandleFunc("POST /v1/sprites/{name}/services/{svc}/stop", s.stopService)
	mux.HandleFunc("POST /v1/sprites/{name}/services/{svc}/restart", s.restartService)
	mux.HandleFunc("GET /v1/sprites/{name}/services/{svc}/logs", s.serviceLogs)
	mux.HandleFunc("DELETE /pooka/v1/sprites/{name}/services/{svc}", s.deleteService)
	mux.HandleFunc("POST /pooka/v1/sprites/{name}/services/{svc}/signal", s.signalService)
}

func (s *Server) listServices(w http.ResponseWriter, r *http.Request) {
	svcs, err := s.Backend.Services(r.Context(), r.PathValue("name"))
	if err != nil {
		writeBackendError(w, err)
		return
	}
	out := make([]serviceResponse, 0, len(svcs))
	for _, svc := range svcs {
		out = append(out, toService(svc))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) {
	svcs, err := s.Backend.Services(r.Context(), r.PathValue("name"))
	if err != nil {
		writeBackendError(w, err)
		return
	}
	for _, svc := range svcs {
		if svc.Name == r.PathValue("svc") {
			writeJSON(w, http.StatusOK, toService(svc))
			return
		}
	}
	writeError(w, http.StatusNotFound, "service not found: "+r.PathValue("svc"))
}

// seconds reads an integer-seconds query parameter with a default.
func seconds(r *http.Request, key string, def time.Duration) (time.Duration, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 86400 {
		return 0, errors.New("invalid " + key + ": use a number of seconds")
	}
	return time.Duration(n) * time.Second, nil
}

func (s *Server) putService(w http.ResponseWriter, r *http.Request) {
	name, svc := r.PathValue("name"), r.PathValue("svc")
	var req serviceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	wait, err := seconds(r, "duration", 5*time.Second)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	spec := backend.ServiceSpec{Name: svc, Cmd: req.Cmd, Args: req.Args, Env: req.Env, Dir: req.Dir, Needs: req.Needs}
	if req.HTTPPort != nil {
		spec.HTTPPort = *req.HTTPPort
	}
	out, err := s.Backend.PutService(r.Context(), name, spec, wait)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toService(out))
}

func (s *Server) deleteService(w http.ResponseWriter, r *http.Request) {
	s.noContent(w, s.Backend.DeleteService(r.Context(), r.PathValue("name"), r.PathValue("svc")))
}

func (s *Server) signalService(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Signal string `json:"signal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.Signal == "" {
		req.Signal = "TERM"
	}
	svc, err := s.Backend.ControlService(r.Context(), r.PathValue("name"), r.PathValue("svc"), backend.ServiceAction{Op: "signal", Signal: req.Signal})
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toService(svc))
}

// serviceEvent is one ndjson line of the service streams: the Sprites
// ServiceLog*Event shapes. Timestamps are milliseconds.
type serviceEvent struct {
	Type      string `json:"type"`
	Data      string `json:"data,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Timestamp int64  `json:"timestamp"`
}

// serviceStream writes serviceEvents as ndjson.
type serviceStream struct {
	w   http.ResponseWriter
	f   http.Flusher
	now func() time.Time
}

func (s *Server) newServiceStream(w http.ResponseWriter) *serviceStream {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	f, _ := w.(http.Flusher)
	return &serviceStream{w: w, f: f, now: s.now}
}

func (st *serviceStream) send(ev serviceEvent) {
	if ev.Timestamp == 0 {
		ev.Timestamp = st.now().UnixMilli()
	}
	_ = json.NewEncoder(st.w).Encode(ev)
	if st.f != nil {
		st.f.Flush()
	}
}

func (st *serviceStream) line(l backend.LogLine) {
	st.send(serviceEvent{Type: l.Stream, Data: l.Data, Timestamp: l.Time.UnixMilli()})
}

func (st *serviceStream) fail(err error) { st.send(serviceEvent{Type: "error", Data: err.Error()}) }

// serviceLogs streams the journal: `lines` past lines (default all; an explicit
// 0 means none), then new lines for `duration` seconds (default 0).
func (s *Server) serviceLogs(w http.ResponseWriter, r *http.Request) {
	name, svc := r.PathValue("name"), r.PathValue("svc")
	follow, err := seconds(r, "duration", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	lines, sinceNow := 0, false
	if v := r.URL.Query().Get("lines"); v != "" {
		if lines, err = strconv.Atoi(v); err != nil || lines < 0 {
			writeError(w, http.StatusBadRequest, "invalid lines: use a number")
			return
		}
		sinceNow = lines == 0 // an explicit 0 asks for new lines only
	}
	if _, err := s.Backend.Get(r.Context(), name); err != nil {
		writeBackendError(w, err)
		return
	}
	st := s.newServiceStream(w)
	err = s.Backend.ServiceLogs(r.Context(), name, svc, backend.LogOptions{Lines: lines, Follow: follow, SinceNow: sinceNow}, st.line)
	if err != nil {
		st.fail(err)
		return
	}
	st.send(serviceEvent{Type: "complete"})
}

// controlStream runs an action and answers the Sprites ndjson stream: the
// lifecycle events, then new log lines for `duration`, then complete. A stop
// streams no logs.
func (s *Server) controlStream(w http.ResponseWriter, r *http.Request, op string) {
	name, svc := r.PathValue("name"), r.PathValue("svc")
	follow, err := seconds(r, "duration", 5*time.Second)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.Backend.Get(r.Context(), name); err != nil {
		writeBackendError(w, err)
		return
	}
	// The action itself completes even when the client leaves.
	ctx := context.WithoutCancel(r.Context())
	st := s.newServiceStream(w)
	if op == "stop" || op == "restart" {
		st.send(serviceEvent{Type: "stopping"})
		out, err := s.Backend.ControlService(ctx, name, svc, backend.ServiceAction{Op: "stop"})
		if err != nil {
			st.fail(err)
			return
		}
		code := out.State.ExitCode
		st.send(serviceEvent{Type: "stopped", ExitCode: &code})
		if op == "stop" {
			st.send(serviceEvent{Type: "complete"})
			return
		}
	}
	if _, err := s.Backend.ControlService(ctx, name, svc, backend.ServiceAction{Op: "start"}); err != nil {
		st.fail(err)
		return
	}
	st.send(serviceEvent{Type: "started"})
	if follow > 0 {
		if err := s.Backend.ServiceLogs(r.Context(), name, svc, backend.LogOptions{SinceNow: true, Follow: follow}, st.line); err != nil && r.Context().Err() == nil {
			st.fail(err)
			return
		}
	}
	st.send(serviceEvent{Type: "complete"})
}

func (s *Server) startService(w http.ResponseWriter, r *http.Request) {
	s.controlStream(w, r, "start")
}

func (s *Server) stopService(w http.ResponseWriter, r *http.Request) {
	s.controlStream(w, r, "stop")
}

func (s *Server) restartService(w http.ResponseWriter, r *http.Request) {
	s.controlStream(w, r, "restart")
}
