package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func TestServicesRoundTrip(t *testing.T) {
	c, fb := newClient(t)
	ctx := context.Background()

	spec := backend.ServiceSpec{Name: "web", Cmd: "python", Args: []string{"-m", "http.server"}, Env: map[string]string{"A": "1"}, Dir: "/srv", HTTPPort: 8000}
	svc, err := c.PutService(ctx, "dev1", spec, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if svc.Name != "web" || svc.Cmd != "python" || svc.HTTPPort != 8000 || svc.Env["A"] != "1" || svc.Dir != "/srv" || svc.State.Status != "running" || svc.State.PID != 100 || svc.State.StartedAt.IsZero() {
		t.Errorf("put: %+v", svc)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "putservice dev1 web wait=3s") {
		t.Errorf("calls: %v", fb.Calls)
	}
	// Get reports the port under pooka.
	if e, err := c.Get(ctx, "dev1"); err != nil || e.HTTPPort == nil || *e.HTTPPort != 8000 {
		t.Errorf("env http_port: %v %+v", err, e)
	}

	svcs, err := c.Services(ctx, "dev1")
	if err != nil || len(svcs) != 1 || svcs[0].Name != "web" || svcs[0].Needs == nil || svcs[0].Args[1] != "http.server" {
		t.Errorf("list: %v %+v", err, svcs)
	}

	if _, err := c.PutService(ctx, "dev1", backend.ServiceSpec{Name: "api", Cmd: "x", HTTPPort: 3000}, 0); !errors.Is(err, backend.ErrExists) {
		t.Errorf("port conflict: %v", err)
	}
	if _, err := c.PutService(ctx, "dev1", backend.ServiceSpec{Name: "Bad", Cmd: "x"}, 0); !errors.Is(err, backend.ErrInvalid) {
		t.Errorf("bad name, must fail before the request: %v", err)
	}

	stopped, err := c.ControlService(ctx, "dev1", "web", backend.ServiceAction{Op: "stop"})
	if err != nil || stopped.State.Status != "stopped" {
		t.Errorf("stop: %v %+v", err, stopped)
	}
	started, err := c.ControlService(ctx, "dev1", "web", backend.ServiceAction{Op: "restart"})
	if err != nil || started.State.Status != "running" {
		t.Errorf("restart: %v %+v", err, started)
	}
	if _, err := c.ControlService(ctx, "dev1", "web", backend.ServiceAction{Op: "signal", Signal: "HUP"}); err != nil {
		t.Errorf("signal: %v", err)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "service signal dev1 web HUP") {
		t.Errorf("signal not sent: %v", fb.Calls)
	}
	if _, err := c.ControlService(ctx, "dev1", "nope", backend.ServiceAction{Op: "start"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("control missing: %v", err)
	}

	var lines []backend.LogLine
	if err := c.ServiceLogs(ctx, "dev1", "web", backend.LogOptions{Lines: 5}, func(l backend.LogLine) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0].Data != "started\n" || lines[1].Stream != "stderr" || lines[1].Time.Format(time.RFC3339) != "2026-11-19T08:00:01Z" {
		t.Errorf("logs: %+v", lines)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "logs dev1 web lines=5 follow=0s") {
		t.Errorf("log options: %v", fb.Calls)
	}
	// A follow the caller cancels is not an error.
	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := c.ServiceLogs(cctx, "dev1", "web", backend.LogOptions{Follow: time.Hour}, func(backend.LogLine) {}); err != nil {
		t.Errorf("cancelled follow: %v", err)
	}

	if err := c.DeleteService(ctx, "dev1", "web"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteService(ctx, "dev1", "web"); !errors.Is(err, backend.ErrNotFound) {
		t.Errorf("delete again: %v", err)
	}
}
