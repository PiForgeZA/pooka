package guest

import (
	"context"
	"testing"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Real output from an environment on 2026-12-14: a resolver on loopback, postfix
// on 127.0.0.1 and ::1, sshd on both wildcards, python on 0.0.0.0 and on
// 127.0.0.1:9999.
const ssOut = `LISTEN 0      4096   127.0.0.53%lo:53   0.0.0.0:* users:(("systemd-resolve",pid=169,fd=15))
LISTEN 0      100        127.0.0.1:25   0.0.0.0:* users:(("master",pid=490,fd=13))
LISTEN 0      5            0.0.0.0:8000 0.0.0.0:* users:(("python3",pid=595,fd=3))
LISTEN 0      4096         0.0.0.0:22   0.0.0.0:* users:(("sshd",pid=519,fd=3),("systemd",pid=1,fd=67))
LISTEN 0      128        127.0.0.1:9999 0.0.0.0:* users:(("python3",pid=622,fd=3))
LISTEN 0      4096      127.0.0.54:53   0.0.0.0:* users:(("systemd-resolve",pid=169,fd=17))
LISTEN 0      4096            [::]:22      [::]:* users:(("sshd",pid=519,fd=4),("systemd",pid=1,fd=68))
LISTEN 0      100            [::1]:25      [::]:* users:(("master",pid=490,fd=14))
`

func TestParseSS(t *testing.T) {
	ports := parseSS(ssOut)
	want := []backend.Port{
		{Port: 22, Address: "0.0.0.0", PID: 519, Process: "sshd"},
		{Port: 25, Address: "127.0.0.1", Loopback: true, PID: 490, Process: "master"},
		{Port: 53, Address: "127.0.0.53", Loopback: true, PID: 169, Process: "systemd-resolve"},
		{Port: 8000, Address: "0.0.0.0", PID: 595, Process: "python3"},
		{Port: 9999, Address: "127.0.0.1", Loopback: true, PID: 622, Process: "python3"},
	}
	if len(ports) != len(want) {
		t.Fatalf("got %+v", ports)
	}
	for i := range want {
		if ports[i] != want[i] {
			t.Errorf("port %d: got %+v want %+v", i, ports[i], want[i])
		}
	}
	mixed := parseSS("LISTEN 0 1 127.0.0.1:80 0.0.0.0:* users:((\"a\",pid=1,fd=1))\nLISTEN 0 1 10.0.0.5:80 0.0.0.0:* users:((\"a\",pid=1,fd=2))\n")
	if len(mixed) != 1 || mixed[0].Loopback || mixed[0].Address != "10.0.0.5" {
		t.Errorf("loopback plus interface bind: %+v", mixed)
	}
	if len(parseSS("")) != 0 || len(parseSS("garbage\n")) != 0 {
		t.Error("empty or bad output must give no ports")
	}
}

func TestPorts(t *testing.T) {
	f := &fakeExec{out: map[string]string{"ss -Hltnp": ssOut}}
	ports, err := Ports(context.Background(), f.exec)
	if err != nil || len(ports) != 5 || !f.roots[0] {
		t.Fatalf("%v %d root=%v", err, len(ports), f.roots)
	}
	f = &fakeExec{exit: map[string]int{"ss": 255}, err: map[string]string{"ss": "ss: not found"}}
	if _, err := Ports(context.Background(), f.exec); err == nil {
		t.Fatal("a failed ss must be an error")
	}
}
