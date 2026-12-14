package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Ports watch (SPEC 19.3) over the daemon's WebSocket.

type wirePortFields struct {
	Port     int    `json:"port"`
	Address  string `json:"address"`
	PID      int    `json:"pid"`
	Process  string `json:"process"`
	Loopback bool   `json:"loopback"`
}

type portWire struct {
	wirePortFields
	Type    string           `json:"type"`
	Ports   []wirePortFields `json:"ports"`
	Message string           `json:"message"`
}

func wirePort(f wirePortFields) backend.Port {
	return backend.Port{Port: f.Port, PID: f.PID, Process: f.Process, URL: f.Address, Loopback: f.Loopback}
}

// WatchPorts streams port events until ctx ends, which is a normal end, or the
// daemon closes the stream.
func (c *Client) WatchPorts(ctx context.Context, name string, fn func(backend.PortEvent)) error {
	wsURL := c.URL + spritePath(name, "ports", "watch")
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: c.headers()})
	if c.Debug != nil {
		status := "error"
		if resp != nil {
			status = strconv.Itoa(resp.StatusCode)
		}
		fmt.Fprintf(c.Debug, "[daemon ws %s] ports/watch %s\n", status, name)
	}
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return c.statusError(resp)
		}
		return c.reachError(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return fmt.Errorf("ports watch ended: %w", err)
		}
		var m portWire
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "port_list":
			ev := backend.PortEvent{Type: m.Type}
			for _, p := range m.Ports {
				ev.Ports = append(ev.Ports, wirePort(p))
			}
			fn(ev)
		case "port_opened", "port_closed":
			fn(backend.PortEvent{Type: m.Type, Ports: []backend.Port{wirePort(m.wirePortFields)}})
		case "error":
			return errors.New(m.Message)
		}
	}
}

// Ports takes one snapshot: the port_list that opens a watch.
func (c *Client) Ports(ctx context.Context, name string) ([]backend.Port, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var ports []backend.Port
	got := false
	err := c.WatchPorts(ctx, name, func(ev backend.PortEvent) {
		if ev.Type == "port_list" && !got {
			ports, got = ev.Ports, true
			cancel()
		}
	})
	if err != nil && !got {
		return nil, err
	}
	if !got {
		return nil, errors.New("ports watch ended before the first list")
	}
	return ports, nil
}
