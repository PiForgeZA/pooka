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
started by the first connection.`,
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
	var wg sync.WaitGroup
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
						warn("%s:%d: %v", name, remote, err)
						return
					}
					if err := relayConns(conn, inside); err != nil {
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
	wg.Wait()
	return nil
}

// relayConns copies both ways until either side ends. It returns the error
// that ended the inside connection when the daemon rejected the tunnel.
func relayConns(local, inside net.Conn) error {
	done := make(chan error, 2)
	go func() { _, err := io.Copy(local, inside); done <- err }()
	go func() { _, _ = io.Copy(inside, local); done <- nil }()
	err := <-done
	local.Close()
	inside.Close()
	<-done
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "StatusNormalClosure") {
		return err
	}
	return nil
}
