package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Ports watch (SPEC 19.3). One poll loop per environment runs while at least
// one watcher is connected. It snapshots the listeners through Backend.Ports
// once per PortsPoll and sends the differences to every watcher.

// defaultPortsPoll is the snapshot interval.
const defaultPortsPoll = time.Second

// portWatch is the shared state of one environment's loop.
type portWatch struct {
	subs   map[chan backend.PortEvent]struct{}
	last   []backend.Port
	primed bool // last holds a snapshot
	cancel context.CancelFunc
}

// subscribePorts adds a watcher and starts the loop when it is the first. A
// watcher that joins a running loop gets the current snapshot at once.
func (s *Server) subscribePorts(name string) (<-chan backend.PortEvent, func()) {
	ch := make(chan backend.PortEvent, 64)
	s.mu.Lock()
	if s.portWatches == nil {
		s.portWatches = map[string]*portWatch{}
	}
	w, ok := s.portWatches[name]
	if !ok {
		ctx, cancel := context.WithCancel(context.Background())
		w = &portWatch{subs: map[chan backend.PortEvent]struct{}{}, cancel: cancel}
		s.portWatches[name] = w
		go s.pollPorts(ctx, name, w)
	}
	w.subs[ch] = struct{}{}
	if w.primed {
		ch <- backend.PortEvent{Type: "port_list", Ports: append([]backend.Port{}, w.last...)}
	}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(w.subs, ch)
		if len(w.subs) == 0 && s.portWatches[name] == w {
			w.cancel()
			delete(s.portWatches, name)
		}
	}
}

// broadcast sends one event to every subscriber without blocking the loop: a
// subscriber that cannot keep up misses events, its socket writer is the slow
// part and it will close.
func (s *Server) broadcastPorts(w *portWatch, ev backend.PortEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range w.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Server) pollPorts(ctx context.Context, name string, w *portWatch) {
	interval := s.PortsPoll
	if interval <= 0 {
		interval = defaultPortsPoll
	}
	for {
		ports, err := s.Backend.Ports(ctx, name)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.broadcastPorts(w, backend.PortEvent{Type: "error", Message: err.Error()})
			// The loop ends; the watchers close on the error. A new watcher
			// starts a new loop.
			s.mu.Lock()
			if s.portWatches[name] == w {
				delete(s.portWatches, name)
			}
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		primed, last := w.primed, w.last
		w.last, w.primed = ports, true
		s.mu.Unlock()
		if !primed {
			s.broadcastPorts(w, backend.PortEvent{Type: "port_list", Ports: ports})
		} else {
			opened, closed := backend.DiffPorts(last, ports)
			for _, p := range opened {
				s.broadcastPorts(w, backend.PortEvent{Type: "port_opened", Ports: []backend.Port{p}})
			}
			for _, p := range closed {
				s.broadcastPorts(w, backend.PortEvent{Type: "port_closed", Ports: []backend.Port{p}})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// portMessage is the Sprites PortNotificationMessage.
type portMessage struct {
	Type    string `json:"type"`
	Port    int    `json:"port"`
	Address string `json:"address"`
	PID     int    `json:"pid"`
}

func portMsg(typ string, env backend.Env, p backend.Port) portMessage {
	return portMessage{Type: typ, Port: p.Port, Address: backend.PortURL(env, p), PID: p.PID}
}

// portsWatch serves WebSocket GET /v1/sprites/{name}/ports/watch.
func (s *Server) portsWatch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	env, err := s.Backend.Get(r.Context(), name)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	if env.Status != "running" {
		writeError(w, http.StatusConflict, name+" is stopped; start it to watch its ports")
		return
	}
	env.URL = s.URLFor(name)
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() { // the client sends nothing; a read error means it left
		for {
			if _, _, err := c.Read(ctx); err != nil {
				cancel()
				return
			}
		}
	}()
	events, unsubscribe := s.subscribePorts(name)
	defer unsubscribe()
	var wmu sync.Mutex
	send := func(v any) error {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			var msg any
			switch ev.Type {
			case "port_list":
				list := make([]portMessage, 0, len(ev.Ports))
				for _, p := range ev.Ports {
					list = append(list, portMsg("port_list", env, p))
				}
				msg = map[string]any{"type": "port_list", "ports": list}
			case "port_opened", "port_closed":
				msg = portMsg(ev.Type, env, ev.Ports[0])
			case "error":
				_ = send(map[string]string{"type": "error", "message": ev.Message})
				_ = c.Close(websocket.StatusInternalError, "ports watch ended")
				return
			}
			if err := send(msg); err != nil {
				return
			}
		}
	}
}
