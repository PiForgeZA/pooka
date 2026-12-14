package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Services over the daemon (SPEC 19.1): the Sprites services endpoints, plus the
// pooka extensions for delete and signal.

type serviceInfo struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Dir      string            `json:"dir"`
	HTTPPort *int              `json:"http_port"`
	Needs    []string          `json:"needs"`
	State    *struct {
		PID       int    `json:"pid"`
		StartedAt string `json:"started_at"`
		Status    string `json:"status"`
		Error     string `json:"error"`
	} `json:"state"`
}

func toServiceBackend(si serviceInfo) backend.Service {
	s := backend.Service{ServiceSpec: backend.ServiceSpec{Name: si.Name, Cmd: si.Cmd, Args: si.Args, Env: si.Env, Dir: si.Dir, Needs: si.Needs}}
	if s.Args == nil {
		s.Args = []string{}
	}
	if s.Needs == nil {
		s.Needs = []string{}
	}
	if si.HTTPPort != nil {
		s.HTTPPort = *si.HTTPPort
	}
	if si.State != nil {
		s.State = backend.ServiceState{Status: si.State.Status, PID: si.State.PID, Error: si.State.Error}
		if t, err := time.Parse(time.RFC3339, si.State.StartedAt); err == nil {
			s.State.StartedAt = t
		}
	}
	return s
}

func servicePath(name, svc string, rest ...string) string {
	return spritePath(name, append([]string{"services", url.PathEscape(svc)}, rest...)...)
}

func (c *Client) Services(ctx context.Context, name string) ([]backend.Service, error) {
	var list []serviceInfo
	if err := c.doJSON(ctx, http.MethodGet, spritePath(name, "services"), nil, nil, &list); err != nil {
		return nil, err
	}
	out := make([]backend.Service, 0, len(list))
	for _, si := range list {
		out = append(out, toServiceBackend(si))
	}
	return out, nil
}

func (c *Client) PutService(ctx context.Context, name string, spec backend.ServiceSpec, wait time.Duration) (backend.Service, error) {
	if err := backend.ValidateServiceSpec(spec); err != nil {
		return backend.Service{}, err
	}
	req := map[string]any{"cmd": spec.Cmd, "args": orEmpty(spec.Args), "needs": orEmpty(spec.Needs), "env": spec.Env, "dir": spec.Dir}
	if spec.HTTPPort != 0 {
		req["http_port"] = spec.HTTPPort
	}
	q := url.Values{"duration": {strconv.Itoa(int(wait / time.Second))}}
	var si serviceInfo
	if err := c.doJSON(ctx, http.MethodPut, servicePath(name, spec.Name), q, req, &si); err != nil {
		return backend.Service{}, err
	}
	return toServiceBackend(si), nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (c *Client) DeleteService(ctx context.Context, name, svc string) error {
	return c.doJSON(ctx, http.MethodDelete, pookaPath(name, "services", url.PathEscape(svc)), nil, nil, nil)
}

// ControlService drives the Sprites start, stop and restart streams, or the
// pooka signal extension. The stream's log lines go to Progress.
func (c *Client) ControlService(ctx context.Context, name, svc string, a backend.ServiceAction) (backend.Service, error) {
	if err := backend.ValidateServiceAction(a); err != nil {
		return backend.Service{}, err
	}
	if a.Op == "signal" {
		var si serviceInfo
		if err := c.doJSON(ctx, http.MethodPost, pookaPath(name, "services", url.PathEscape(svc), "signal"), nil, map[string]string{"signal": a.Signal}, &si); err != nil {
			return backend.Service{}, err
		}
		return toServiceBackend(si), nil
	}
	// Do not wait for logs: the CLI shows the state instead.
	resp, err := c.do(ctx, http.MethodPost, servicePath(name, svc, a.Op), url.Values{"duration": {"0"}}, nil)
	if err != nil {
		return backend.Service{}, err
	}
	defer resp.Body.Close()
	if err := c.readServiceStream(resp.Body, nil); err != nil {
		return backend.Service{}, err
	}
	svcs, err := c.Services(ctx, name)
	if err != nil {
		return backend.Service{}, err
	}
	for _, s := range svcs {
		if s.Name == svc {
			return s, nil
		}
	}
	return backend.Service{}, fmt.Errorf("service %s: %w", svc, backend.ErrNotFound)
}

// readServiceStream consumes a service ndjson stream. Log lines go to fn when
// set. It returns nil on complete and the message of an error event.
func (c *Client) readServiceStream(body io.Reader, fn func(backend.LogLine)) error {
	dec := json.NewDecoder(body)
	for {
		var ev struct {
			Type      string `json:"type"`
			Data      string `json:"data"`
			Timestamp int64  `json:"timestamp"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("pookad closed the stream before the operation finished")
			}
			return c.reachError(err)
		}
		switch ev.Type {
		case "stdout", "stderr":
			if fn != nil {
				fn(backend.LogLine{Time: time.UnixMilli(ev.Timestamp).UTC(), Stream: ev.Type, Data: ev.Data})
			}
		case "complete":
			return nil
		case "error":
			return errors.New(ev.Data)
		}
	}
}

func (c *Client) ServiceLogs(ctx context.Context, name, svc string, opts backend.LogOptions, fn func(backend.LogLine)) error {
	q := url.Values{}
	if opts.Lines > 0 {
		q.Set("lines", strconv.Itoa(opts.Lines))
	}
	if opts.SinceNow {
		q.Set("lines", "0")
	}
	if opts.Follow > 0 {
		q.Set("duration", strconv.Itoa(int(opts.Follow/time.Second)))
	}
	resp, err := c.do(ctx, http.MethodGet, servicePath(name, svc, "logs"), q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	err = c.readServiceStream(resp.Body, fn)
	if ctx.Err() != nil {
		return nil // the caller ended a follow
	}
	return err
}
