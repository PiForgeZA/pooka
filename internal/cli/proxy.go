package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// pooka proxy <name> <local>[:<remote>]... (SPEC 19.5). Each mapping listens
// on 127.0.0.1:<local> and opens one daemon tunnel per accepted connection.
// Over SSH the command names the `ssh -L` command to use instead.

type portMap struct{ local, remote int }

func parsePortMap(spec string) (portMap, error) {
	l, r, has := strings.Cut(spec, ":")
	if !has {
		r = l
	}
	local, err := strconv.Atoi(l)
	if err != nil || local < 0 || local > 65535 {
		return portMap{}, fmt.Errorf("bad local port in %q: want <local>[:<remote>]", spec)
	}
	remote, err := strconv.Atoi(r)
	if err != nil || remote < 1 || remote > 65535 {
		return portMap{}, fmt.Errorf("bad remote port in %q: want <local>[:<remote>]", spec)
	}
	return portMap{local, remote}, nil
}

func (a *App) proxyCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "proxy <name> <local>[:<remote>]...",
		Short: "Forward local ports to ports inside an environment until Ctrl-C (daemon transport)",
		Long: `Listens on 127.0.0.1:<local> for each mapping and forwards every connection to
<remote> inside the environment through the daemon. A single number maps the same
port on both sides. A local port of 0 picks a free port. A stopped environment is
started by the first connection. The first argument is the environment name; with
an active environment from "pooka use", pass it as -n <name>.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rest, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			if len(rest) == 0 {
				return errors.New("give at least one port: pooka proxy <name> <local>[:<remote>]...")
			}
			var maps []portMap
			for _, spec := range rest {
				m, err := parsePortMap(spec)
				if err != nil {
					return err
				}
				maps = append(maps, m)
			}
			tp, ok := a.Backend.(backend.TCPProxier)
			if !ok {
				var flags []string
				for _, m := range maps {
					flags = append(flags, fmt.Sprintf("-L %d:localhost:%d", m.local, m.remote))
				}
				return fmt.Errorf("%w; over SSH, use:\n  ssh -N %s %s%s", backend.ErrNeedsDaemon, strings.Join(flags, " "), name, SSHSuffix)
			}
			if _, err := a.Backend.Get(cmd.Context(), name); err != nil {
				return err
			}
			return a.serveProxy(cmd.Context(), tp, name, maps)
		},
	}
	addNameFlag(c)
	return c
}

func (a *App) serveProxy(ctx context.Context, tp backend.TCPProxier, name string, maps []portMap) error {
	var errMu sync.Mutex
	warn := func(format string, args ...any) {
		errMu.Lock()
		defer errMu.Unlock()
		fmt.Fprintf(a.Err, "pooka: "+format+"\n", args...)
	}
	var listeners []net.Listener
	for _, m := range maps {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(m.local)))
		if err != nil {
			for _, l := range listeners {
				l.Close()
			}
			return err
		}
		listeners = append(listeners, ln)
		fmt.Fprintf(a.Out, "listening on %s -> %s:%d\n", ln.Addr(), name, m.remote)
	}
	// Open tunnels are closed when the command ends.
	var wg sync.WaitGroup
	var liveMu sync.Mutex
	live := map[net.Conn]struct{}{}
	track := func(c net.Conn, on bool) {
		liveMu.Lock()
		defer liveMu.Unlock()
		if on {
			live[c] = struct{}{}
		} else {
			delete(live, c)
		}
	}
	for i, ln := range listeners {
		remote := maps[i].remote
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return // the listener is closed
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer conn.Close()
					inside, err := tp.ProxyTCP(ctx, name, remote)
					if err != nil {
						if ctx.Err() == nil {
							warn("%s:%d: %v", name, remote, err)
						}
						return
					}
					track(inside, true)
					defer track(inside, false)
					if err := relayConns(conn, inside); err != nil && ctx.Err() == nil {
						warn("%s:%d: %v", name, remote, err)
					}
				}()
			}
		}()
	}
	<-ctx.Done()
	for _, ln := range listeners {
		ln.Close()
	}
	liveMu.Lock()
	for c := range live {
		c.Close()
	}
	liveMu.Unlock()
	wg.Wait()
	return nil
}

// relayConns copies both ways. A local client that stops sending still gets
// the answer: the tunnel ends when the inside stops sending or either side
// fails. It returns the error that ended the tunnel, such as the daemon's
// reason for rejecting it.
func relayConns(local, inside net.Conn) error {
	fromInside := make(chan error, 1)
	toInside := make(chan error, 1)
	go func() { _, err := io.Copy(local, inside); fromInside <- err }()
	go func() { _, err := io.Copy(inside, local); toInside <- err }()
	var err error
	select {
	case err = <-fromInside:
	case err = <-toInside:
		if err == nil { // the local client half-closed; wait for the answer
			err = <-fromInside
		}
	}
	local.Close()
	inside.Close()
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "StatusNormalClosure") {
		return err
	}
	return nil
}
