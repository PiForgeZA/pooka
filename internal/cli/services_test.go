package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func (f *fakeBackend) Services(_ context.Context, name string) ([]backend.Service, error) {
	f.rec("services " + name)
	return []backend.Service{
		{ServiceSpec: backend.ServiceSpec{Name: "db", Cmd: "postgres", Args: []string{"-D", "/data"}}, State: backend.ServiceState{Status: "running", PID: 42}},
		{ServiceSpec: backend.ServiceSpec{Name: "web", Cmd: "python", Needs: []string{"db"}, HTTPPort: 8000}, State: backend.ServiceState{Status: "failed", Error: "exit-code (status 1)"}},
	}, nil
}

func (f *fakeBackend) PutService(_ context.Context, name string, s backend.ServiceSpec, wait time.Duration) (backend.Service, error) {
	f.rec(fmt.Sprintf("put %s %s cmd=%s args=%s needs=%s port=%d env=%v dir=%s wait=%s", name, s.Name, s.Cmd, strings.Join(s.Args, ","), strings.Join(s.Needs, ","), s.HTTPPort, s.Env, s.Dir, wait))
	st := backend.ServiceState{Status: "running", PID: 7}
	if s.Cmd == "bad" {
		st = backend.ServiceState{Status: "failed", Error: "exit-code (status 203)"}
	}
	return backend.Service{ServiceSpec: s, State: st}, nil
}

func (f *fakeBackend) DeleteService(_ context.Context, name, svc string) error {
	f.rec("delservice " + name + " " + svc)
	return nil
}

func (f *fakeBackend) ControlService(_ context.Context, name, svc string, a backend.ServiceAction) (backend.Service, error) {
	f.rec("control " + name + " " + svc + " " + a.Op)
	status := "running"
	if a.Op == "stop" {
		status = "stopped"
	}
	return backend.Service{State: backend.ServiceState{Status: status, PID: 9}}, nil
}

func (f *fakeBackend) ServiceLogs(_ context.Context, name, svc string, o backend.LogOptions, fn func(backend.LogLine)) error {
	f.rec(fmt.Sprintf("logs %s %s lines=%d follow=%s", name, svc, o.Lines, o.Follow))
	fn(backend.LogLine{Stream: "stdout", Data: "hello\n"})
	fn(backend.LogLine{Stream: "stderr", Data: "oops\n"})
	return nil
}

func TestServicesCommands(t *testing.T) {
	cases := []struct {
		args     []string
		active   string
		wantCall string
		wantOut  string
		wantErr  string
	}{
		{[]string{"services", "ls", "dev1"}, "", "services dev1", "failed: exit-code (status 1)", ""},
		{[]string{"services", "ls"}, "dev2", "services dev2", "running", ""},
		{[]string{"services", "create", "dev1", "web", "--needs", "db,cache", "--http-port", "8000", "--env", "A=1", "--env", "B=x y", "--dir", "/srv", "--duration", "2s", "--", "python", "-m", "http.server"},
			"", "put dev1 web cmd=python args=-m,http.server needs=db,cache port=8000 env=map[A:1 B:x y] dir=/srv wait=2s", "web: running (pid 7)", ""},
		{[]string{"services", "create", "web", "--", "node", "app.js"}, "dev2", "put dev2 web cmd=node args=app.js needs= port=0 env=map[] dir= wait=5s", "web: running", ""},
		{[]string{"services", "create", "dev1", "web", "--", "bad"}, "", "put dev1 web cmd=bad", "web: failed: exit-code (status 203)", "not running"},
		{[]string{"services", "create", "dev1", "web"}, "", "", "", "no command given"},
		{[]string{"services", "create", "--env", "NOEQ", "dev1", "web", "--", "x"}, "", "", "", "KEY=VALUE"},
		{[]string{"services", "rm", "dev1", "web"}, "", "delservice dev1 web", "", ""},
		{[]string{"services", "stop", "web"}, "dev1", "control dev1 web stop", "web: stopped", ""},
		{[]string{"services", "restart", "dev1", "web"}, "", "control dev1 web restart", "web: running (pid 9)", ""},
		{[]string{"services", "logs", "dev1", "web", "-l", "20"}, "", "logs dev1 web lines=20 follow=0s", "hello", ""},
		{[]string{"services", "logs", "dev1", "web", "-f"}, "", "logs dev1 web lines=0 follow=24h0m0s", "hello", ""},
		{[]string{"services", "logs"}, "", "", "", "accepts between 1 and 2"},
		{[]string{"services", "rm", "web"}, "", "", "", "no environment given"},
	}
	for _, c := range cases {
		fb := &fakeBackend{}
		a, out, errb := newApp(fb, "", c.active)
		code := a.Execute(context.Background(), c.args)
		all := strings.Join(fb.calls, "\n")
		if c.wantCall != "" && !strings.Contains(all, c.wantCall) {
			t.Errorf("%v: calls %q, want %q", c.args, all, c.wantCall)
		}
		if c.wantOut != "" && !strings.Contains(out.String(), c.wantOut) {
			t.Errorf("%v: out %q, want %q", c.args, out.String(), c.wantOut)
		}
		if c.wantErr == "" && code != 0 {
			t.Errorf("%v: exit %d: %s", c.args, code, errb.String())
		}
		if c.wantErr != "" && (code == 0 || !strings.Contains(errb.String(), c.wantErr)) {
			t.Errorf("%v: exit %d err %q, want %q", c.args, code, errb.String(), c.wantErr)
		}
	}
	// stderr log lines go to stderr.
	fb := &fakeBackend{}
	a, out, errb := newApp(fb, "", "")
	a.Execute(context.Background(), []string{"services", "logs", "dev1", "web"})
	if out.String() != "hello\n" || errb.String() != "oops\n" {
		t.Errorf("streams: out=%q err=%q", out.String(), errb.String())
	}
	// The table has one row per service with its fields in order.
	fb = &fakeBackend{}
	a, out, _ = newApp(fb, "", "")
	a.Execute(context.Background(), []string{"services", "ls", "dev1"})
	rows := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rows) != 3 || !strings.HasPrefix(rows[0], "SERVICE") {
		t.Fatalf("table: %q", out.String())
	}
	if f := strings.Fields(rows[1]); f[0] != "db" || f[1] != "running" || f[2] != "42" || f[3] != "-" || f[4] != "-" || f[5] != "postgres" {
		t.Errorf("db row: %q", rows[1])
	}
	if f := strings.Fields(rows[2]); f[0] != "web" || f[len(f)-4] != "-" || f[len(f)-3] != "8000" || f[len(f)-2] != "db" || f[len(f)-1] != "python" {
		t.Errorf("web row: %q", rows[2])
	}
}
