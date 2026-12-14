package guest

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Ports lists the TCP listeners inside the environment with `ss -Hltnp` as
// root (SPEC 19.3). Sockets on the same port, such as 0.0.0.0:22 and [::]:22,
// are one entry.
func Ports(ctx context.Context, exec Exec) ([]backend.Port, error) {
	var out, errb bytes.Buffer
	code, err := exec(ctx, []string{"ss", "-Hltnp"}, backend.ExecOptions{Stdout: &out, Stderr: &errb, Root: true})
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("ss exited %d: %s", code, strings.TrimSpace(errb.String()))
	}
	return parseSS(out.String()), nil
}

var ssProcRe = regexp.MustCompile(`\("([^"]*)",pid=(\d+)`)

// parseSS reads `ss -Hltnp` lines: state, recv-q, send-q, local, peer, users.
func parseSS(out string) []backend.Port {
	byPort := map[int]*backend.Port{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "LISTEN" {
			continue
		}
		host, portStr, err := net.SplitHostPort(f[3])
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			continue
		}
		host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
		if i := strings.IndexByte(host, '%'); i >= 0 { // 127.0.0.53%lo
			host = host[:i]
		}
		ip := net.ParseIP(host)
		loop := ip != nil && ip.IsLoopback()
		var pid int
		var proc string
		if m := ssProcRe.FindStringSubmatch(line); m != nil {
			proc = m[1]
			pid, _ = strconv.Atoi(m[2])
		}
		p, ok := byPort[port]
		if !ok {
			byPort[port] = &backend.Port{Port: port, Address: host, Loopback: loop, PID: pid, Process: proc}
			continue
		}
		// Another socket on the same port: the port is loopback-only when all
		// its sockets are; a wildcard bind is the more useful address.
		wasLoop := p.Loopback
		p.Loopback = p.Loopback && loop
		if !loop && (wasLoop || (ip == nil || ip.IsUnspecified()) && p.Address != "0.0.0.0") {
			p.Address = host
		}
		if p.PID == 0 {
			p.PID, p.Process = pid, proc
		}
	}
	ports := make([]backend.Port, 0, len(byPort))
	for _, p := range byPort {
		ports = append(ports, *p)
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })
	return ports
}
