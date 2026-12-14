package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"

	"github.com/coder/websocket"
)

// ProxyTCP opens the daemon's proxy WebSocket to a port inside the
// environment (SPEC 19.5). The connection carries raw bytes; ctx bounds its
// life. A rejection by the daemon shows as a close error on the first read.
func (c *Client) ProxyTCP(ctx context.Context, name string, port int) (net.Conn, error) {
	wsURL := c.URL + spritePath(name, "proxy")
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: c.headers()})
	if c.Debug != nil {
		status := "error"
		if resp != nil {
			status = strconv.Itoa(resp.StatusCode)
		}
		fmt.Fprintf(c.Debug, "[daemon ws %s] proxy %s port %d\n", status, name, port)
	}
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return nil, c.statusError(resp)
		}
		return nil, c.reachError(err)
	}
	conn.SetReadLimit(16 << 20)
	init, _ := json.Marshal(map[string]any{"host": "localhost", "port": port})
	if err := conn.Write(ctx, websocket.MessageText, init); err != nil {
		conn.CloseNow()
		return nil, err
	}
	return websocket.NetConn(ctx, conn, websocket.MessageBinary), nil
}
