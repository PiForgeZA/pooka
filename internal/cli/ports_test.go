package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func (f *fakeBackend) Ports(_ context.Context, name string) ([]backend.Port, error) {
	f.rec("ports " + name)
	f.portPolls++
	if f.portPolls >= 2 {
		return []backend.Port{{Port: 22, Address: "0.0.0.0", PID: 1, Process: "sshd"}, {Port: 3000, Address: "0.0.0.0", PID: 7, Process: "node"}}, nil
	}
	return []backend.Port{{Port: 22, Address: "0.0.0.0", PID: 1, Process: "sshd"}, {Port: 25, Address: "127.0.0.1", Loopback: true, PID: 2, Process: "master"}}, nil
}

func TestPortsCommand(t *testing.T) {
	fb := &fakeBackend{envs: []backend.Env{{Name: "dev1", Status: "running", IP: "10.0.0.5"}}}
	a, out, errb := newApp(fb, "", "")
	if code := a.Execute(context.Background(), []string{"ports", "dev1"}); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	s := out.String()
	for _, want := range []string{"PORT", "22", "sshd", "http://10.0.0.5:22", "25", "master"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	// Loopback has no address.
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "25") && !strings.HasSuffix(strings.TrimSpace(line), "-") {
			t.Errorf("loopback address must be a dash: %q", line)
		}
	}

	// --watch over a backend without a stream polls and diffs; the context ends it.
	out.Reset()
	fb.portPolls = 0
	a.PortsPoll = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if code := a.Execute(ctx, []string{"ports", "dev1", "--watch"}); code != 0 {
		t.Fatalf("watch: %d %s", code, errb)
	}
	s = out.String()
	if !strings.Contains(s, "listen 22") || !strings.Contains(s, "opened 3000") || !strings.Contains(s, "closed 25") {
		t.Errorf("watch output:\n%s", s)
	}
}

// Over the daemon --watch uses the stream.
type portStreamFake struct {
	*fakeBackend
}

func (f *portStreamFake) WatchPorts(_ context.Context, name string, fn func(backend.PortEvent)) error {
	f.rec("watchports " + name)
	fn(backend.PortEvent{Type: "port_list", Ports: []backend.Port{{Port: 8080, PID: 5, URL: "https://dev1-local.pooka.test"}}})
	fn(backend.PortEvent{Type: "port_opened", Ports: []backend.Port{{Port: 5432, PID: 9, URL: "http://10.0.0.5:5432"}}})
	return nil
}

func TestPortsWatchStream(t *testing.T) {
	fb := &portStreamFake{fakeBackend: &fakeBackend{envs: []backend.Env{{Name: "dev1", Status: "running", IP: "10.0.0.5"}}}}
	a, out, errb := newApp(fb.fakeBackend, "", "")
	a.Backend = fb
	if code := a.Execute(context.Background(), []string{"ports", "dev1", "-w"}); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	s := out.String()
	if !strings.Contains(s, "https://dev1-local.pooka.test") || !strings.Contains(s, "opened 5432") {
		t.Errorf("output:\n%s", s)
	}
	if last := fb.calls[len(fb.calls)-1]; last != "watchports dev1" {
		t.Errorf("calls: %v", fb.calls)
	}
}
