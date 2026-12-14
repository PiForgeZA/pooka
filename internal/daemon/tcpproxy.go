package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// TCP proxy (SPEC 19.5): WebSocket GET /v1/sprites/{name}/proxy. The first
// text message names the port; then binary frames carry raw TCP bytes both
// ways until either side closes.

// TCPDialer connects to a port inside an environment and wakes a stopped one
// first. The proxy package implements it.
type TCPDialer interface {
	Connect(ctx context.Context, name string, port int) (net.Conn, error)
}

type proxyInit struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

func (s *Server) tcpProxy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.TCP == nil {
		writeError(w, http.StatusNotImplemented, "the TCP proxy is not configured on this daemon")
		return
	}
	if _, err := s.Backend.Get(r.Context(), name); err != nil {
		writeBackendError(w, err)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	reject := func(code websocket.StatusCode, reason string) {
		_ = c.Close(code, truncateReason(reason))
	}

	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	typ, data, err := c.Read(rctx)
	rcancel()
	var init proxyInit
	if err != nil || typ != websocket.MessageText || json.Unmarshal(data, &init) != nil {
		reject(websocket.StatusPolicyViolation, `the first message must be {"host":"localhost","port":N}`)
		return
	}
	switch strings.ToLower(init.Host) {
	case "", "localhost", "127.0.0.1", "::1":
	default:
		reject(websocket.StatusPolicyViolation, "host must be localhost: the proxy reaches only the environment")
		return
	}
	if init.Port < 1 || init.Port > 65535 {
		reject(websocket.StatusPolicyViolation, "port must be 1 to 65535")
		return
	}
	conn, err := s.TCP.Connect(ctx, name, init.Port)
	if err != nil {
		reject(websocket.StatusInternalError, err.Error())
		return
	}
	defer conn.Close()
	s.Touch(name) // the open tunnel also holds a TCP connection inside, which blocks idle stop
	relay(websocket.NetConn(ctx, c, websocket.MessageBinary), conn)
	_ = c.Close(websocket.StatusNormalClosure, "")
}

// relay copies both ways and returns when either side ends.
func relay(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
	a.Close()
	b.Close()
	<-done
}

// truncateReason keeps a close reason inside the 123-byte limit.
func truncateReason(s string) string {
	if len(s) > 120 {
		return s[:120]
	}
	return s
}
