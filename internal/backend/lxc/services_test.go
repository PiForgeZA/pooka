package lxc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/host"
)

const showWeb = "Id=pooka-web.service\nActiveState=active\nSubState=running\nMainPID=1567\nExecMainStartTimestamp=Wed 2026-11-19 08:12:35 UTC\nExecMainStatus=0\nResult=success\nNRestarts=0\n"

// listWithWeb is the list script output once web holds http_port 8000.
const listWithWeb = "@@json web.json\n{\"name\":\"web\",\"cmd\":\"python\",\"args\":[],\"needs\":[],\"http_port\":8000}\n@@show\n" + showWeb

func TestPutServiceRecordsHTTPPort(t *testing.T) {
	f := newFake()
	// Every service script runs as root through lxc-attach: sh -lc '<inner>'.
	f.Rules = append([]host.FakeRule{{Prefix: "setpriv --pdeathsig KILL lxc-attach -n 9100", Fn: func(call string, _ int) (string, int) {
		if strings.Contains(call, "systemctl restart") {
			return showWeb, 0
		}
		return "", 0
	}}}, f.Rules...)
	b := newBackend(f)
	svc, err := b.PutService(context.Background(), "dev1", backend.ServiceSpec{Name: "web", Cmd: "python", HTTPPort: 8000}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if svc.State.Status != "running" || svc.State.PID != 1567 {
		t.Errorf("svc: %+v", svc)
	}
	calls := strings.Join(f.Calls, "\n")
	if !strings.Contains(calls, "pooka-services web ") || !strings.Contains(calls, "/etc/systemd/system/pooka-$n.service") || !strings.Contains(calls, `ExecStart=/usr/bin/env "python"`) {
		t.Errorf("script not run with the unit: %s", calls)
	}
	// The description now carries http_port, beside the existing keys.
	set := ""
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "pct set 9100 --description") {
			set = c
		}
	}
	if !strings.Contains(set, `"http_port":8000`) || !strings.Contains(set, `"created"`) {
		t.Errorf("description: %q", set)
	}
	// A stopped environment refuses: Exec needs it running.
	if _, err := b.PutService(context.Background(), "dev2", backend.ServiceSpec{Name: "web", Cmd: "x"}, 0); err == nil || !strings.Contains(err.Error(), "pooka start dev2") {
		t.Errorf("stopped env: %v", err)
	}
}

func TestDeleteServiceClearsHTTPPort(t *testing.T) {
	f := newFake()
	f.Rules = append([]host.FakeRule{{Prefix: "setpriv --pdeathsig KILL lxc-attach -n 9100", Fn: func(call string, _ int) (string, int) {
		if strings.Contains(call, "@@show") {
			return listWithWeb, 0
		}
		return "", 0
	}}}, f.Rules...)
	// dev1's description already holds the port.
	f.Rules = append([]host.FakeRule{{Prefix: "sh -c " + confScript, Stdout: strings.Replace(confOut, `"pooka"%3A"dev"}`, `"pooka"%3A"dev","http_port"%3A8000}`, 1)}}, f.Rules...)
	b := newBackend(f)
	if e, err := b.Get(context.Background(), "dev1"); err != nil || e.HTTPPort == nil || *e.HTTPPort != 8000 {
		t.Fatalf("get http_port: %v %+v", err, e.Settings)
	}
	if err := b.DeleteService(context.Background(), "dev1", "web"); err != nil {
		t.Fatal(err)
	}
	set := ""
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "pct set 9100 --description") {
			set = c
		}
	}
	if set == "" || strings.Contains(set, "http_port") {
		t.Errorf("port not cleared: %q", set)
	}
	// Replacing web without a port also clears it.
	f.Calls = nil
	if _, err := b.PutService(context.Background(), "dev1", backend.ServiceSpec{Name: "web", Cmd: "x"}, 0); err != nil {
		t.Fatal(err)
	}
	cleared := false
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "pct set 9100 --description") && !strings.Contains(c, "http_port") {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("replace without port must clear it: %v", f.Calls)
	}
}
