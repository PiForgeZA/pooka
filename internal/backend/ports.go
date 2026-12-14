package backend

import (
	"context"
	"fmt"
	"sort"
)

// Ports watch (SPEC 19.3).

// Port is one TCP listener inside an environment.
type Port struct {
	Port int
	// Address is the bind address as the environment reports it, such as
	// 0.0.0.0, :: or 127.0.0.1. Empty when the daemon reported the port.
	Address string
	// Loopback is true when every socket on the port is bound to loopback.
	Loopback bool
	PID      int
	Process  string
	// URL is how a client reaches the port from outside, per PortURL. Empty for
	// a loopback-only port.
	URL string
}

// PortEvent is one message of a ports watch: port_list carries Ports,
// port_opened and port_closed carry one port in Ports[0], error carries Message.
type PortEvent struct {
	Type    string
	Ports   []Port
	Message string
}

// PortWatcher streams port events. The daemon client implements it; over SSH
// the CLI polls Ports and diffs.
type PortWatcher interface {
	WatchPorts(ctx context.Context, name string, fn func(PortEvent)) error
}

// PortURL is the address of a port from outside the environment: empty for a
// loopback-only port, the environment URL for its HTTP port (8080 or the
// service http_port) when one is known, else http://<ip>:<port>.
func PortURL(env Env, p Port) string {
	if p.Loopback {
		return ""
	}
	httpPort := 8080
	if env.HTTPPort != nil && *env.HTTPPort > 0 {
		httpPort = *env.HTTPPort
	}
	if p.Port == httpPort && env.URL != "" {
		return env.URL
	}
	if env.IP == "" {
		return ""
	}
	return fmt.Sprintf("http://%s:%d", env.IP, p.Port)
}

// DiffPorts compares two snapshots by port number.
func DiffPorts(old, cur []Port) (opened, closed []Port) {
	was := map[int]Port{}
	for _, p := range old {
		was[p.Port] = p
	}
	now := map[int]bool{}
	for _, p := range cur {
		now[p.Port] = true
		if _, ok := was[p.Port]; !ok {
			opened = append(opened, p)
		}
	}
	for _, p := range old {
		if !now[p.Port] {
			closed = append(closed, p)
		}
	}
	sort.Slice(opened, func(i, j int) bool { return opened[i].Port < opened[j].Port })
	sort.Slice(closed, func(i, j int) bool { return closed[i].Port < closed[j].Port })
	return opened, closed
}
