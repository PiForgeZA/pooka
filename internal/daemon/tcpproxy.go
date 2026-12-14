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

	// A close with a reason must go out before the read context expires,
	// because an expired read context drops the socket without a close frame.
	slow := time.AfterFunc(10*time.Second, func() { reject(websocket.StatusPolicyViolation, "no init message within 10 s") })
	typ, data, err := c.Read(ctx)
	slow.Stop()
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
		s.Log.Printf("proxy: %s port %d: %v", name, init.Port, err)
		reject(websocket.StatusInternalError, err.Error())
		return
	}
	defer conn.Close()
	s.Touch(name) // the open tunnel also holds a TCP connection inside, which blocks idle stop
	relay(websocket.NetConn(ctx, c, websocket.MessageBinary), conn)
	_ = c.Close(websocket.StatusNormalClosure, "")
}

type closeWriter interface{ CloseWrite() error }

// relay copies both ways. When the client stops sending, the inside gets a
// half-close and may still answer; the tunnel ends when the inside stops
// sending or either side fails. WebSocket frames carry no half-close, so the
// inside's end is the end of the tunnel.
func relay(ws, inside net.Conn) {
	toInside := make(chan error, 1)
	fromInside := make(chan error, 1)
	go func() {
		_, err := io.Copy(inside, ws)
		if cw, ok := inside.(closeWriter); ok && err == nil {
			_ = cw.CloseWrite()
		}
		toInside <- err
	}()
	go func() {
		_, err := io.Copy(ws, inside)
		fromInside <- err
	}()
	select {
	case <-fromInside:
	case err := <-toInside:
		if err == nil { // the client half-closed; wait for the answer
			<-fromInside
		}
	}
	ws.Close()
	inside.Close()
}

// truncateReason keeps a close reason inside the 123-byte limit.
func truncateReason(s string) string {
	if len(s) > 120 {
		return s[:120]
	}
	return s
}
