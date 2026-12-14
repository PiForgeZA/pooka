package backend

import (
	"context"
	"net"
)

// TCPProxier opens a connection to a port inside an environment (SPEC 19.5).
// Only the daemon client implements it; over SSH `ssh -L` does the job.
type TCPProxier interface {
	ProxyTCP(ctx context.Context, name string, port int) (net.Conn, error)
}
