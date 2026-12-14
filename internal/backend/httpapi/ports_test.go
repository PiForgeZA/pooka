package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func TestPortsAndWatch(t *testing.T) {
	c, fb := newClient(t)
	fb.SetListeners("dev1", []backend.Port{
		{Port: 22, Address: "0.0.0.0", PID: 519, Process: "sshd"},
		{Port: 25, Address: "127.0.0.1", Loopback: true, PID: 490},
	})
	ctx := context.Background()
	ports, err := c.Ports(ctx, "dev1")
	if err != nil || len(ports) != 2 {
		t.Fatalf("ports: %v %+v", err, ports)
	}
	if ports[0].Port != 22 || ports[0].URL != "http://10.0.0.5:22" || ports[0].PID != 519 || ports[0].Process != "sshd" || ports[0].Loopback || !ports[1].Loopback || ports[1].URL != "" {
		t.Errorf("ports: %+v", ports)
	}

	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var got []backend.PortEvent
	done := make(chan error, 1)
	stopped := false
	go func() {
		done <- c.WatchPorts(wctx, "dev1", func(ev backend.PortEvent) {
			if stopped { // a frame already in flight when the context ended
				return
			}
			got = append(got, ev)
			if ev.Type == "port_list" {
				fb.SetListeners("dev1", []backend.Port{{Port: 3000, Address: "0.0.0.0", PID: 7}})
			}
			if ev.Type == "port_closed" {
				stopped = true
				cancel()
			}
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not end")
	}
	types := ""
	for _, ev := range got {
		types += ev.Type + " "
	}
	if types != "port_list port_opened port_closed " && types != "port_list port_closed port_opened " {
		t.Errorf("events: %q", types)
	}

	if _, err := c.Ports(ctx, "dev2"); err == nil {
		t.Error("a stopped environment must fail")
	}
	fb.PortsErr = map[string]error{"dev1": errors.New("ss: boom")}
	if err := c.WatchPorts(ctx, "dev1", func(backend.PortEvent) {}); err == nil || err.Error() != "ss: boom" {
		t.Errorf("error event: %v", err)
	}
}
