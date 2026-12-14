package cli

import (
	"context"
	"fmt"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// pooka ports <name> [--watch] (SPEC 19.3). Over the daemon a watch streams
// from the ports/watch WebSocket; over SSH the CLI polls Ports once per second
// and diffs.

func (a *App) portsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ports [name]",
		Short: "List the TCP listeners inside an environment",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			watch, _ := cmd.Flags().GetBool("watch")
			env, err := a.Backend.Get(cmd.Context(), name)
			if err != nil {
				return err
			}
			if !watch {
				ports, err := a.Backend.Ports(cmd.Context(), name)
				if err != nil {
					return err
				}
				return a.printPorts(env, ports)
			}
			return a.watchPorts(cmd.Context(), env)
		},
	}
	addNameFlag(c)
	c.Flags().BoolP("watch", "w", false, "print the list, then one line per port that opens or closes, until Ctrl-C")
	return c
}

func portAddress(env backend.Env, p backend.Port) string {
	if p.URL != "" {
		return p.URL
	}
	return backend.PortURL(env, p)
}

func (a *App) printPorts(env backend.Env, ports []backend.Port) error {
	w := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "PORT\tPID\tPROCESS\tADDRESS")
	for _, p := range ports {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", p.Port, orDash(pidString(p.PID)), orDash(p.Process), orDash(portAddress(env, p)))
	}
	return w.Flush()
}

func pidString(pid int) string {
	if pid == 0 {
		return ""
	}
	return strconv.Itoa(pid)
}

// printPortRows writes watch lines: one fixed-width row per port with a verb
// in the first column, so the list and later events line up.
func (a *App) printPortRows(env backend.Env, verb string, ports []backend.Port) {
	for _, p := range ports {
		fmt.Fprintf(a.Out, "%-6s %-6d %-6s %-16s %s\n", verb, p.Port, orDash(pidString(p.PID)), orDash(p.Process), orDash(portAddress(env, p)))
	}
}

func (a *App) printPortEvent(env backend.Env, ev backend.PortEvent) {
	verb := "opened"
	if ev.Type == "port_closed" {
		verb = "closed"
	}
	a.printPortRows(env, verb, ev.Ports)
}

// portsPoll is the SSH watch interval. Tests shorten it.
func (a *App) portsPoll() time.Duration {
	if a.PortsPoll > 0 {
		return a.PortsPoll
	}
	return time.Second
}

func (a *App) watchPorts(ctx context.Context, env backend.Env) error {
	fmt.Fprintf(a.Out, "%-6s %-6s %-6s %-16s %s\n", "EVENT", "PORT", "PID", "PROCESS", "ADDRESS")
	if pw, ok := a.Backend.(backend.PortWatcher); ok {
		return pw.WatchPorts(ctx, env.Name, func(ev backend.PortEvent) {
			if ev.Type == "port_list" {
				a.printPortRows(env, "listen", ev.Ports)
				return
			}
			a.printPortEvent(env, ev)
		})
	}
	last, err := a.Backend.Ports(ctx, env.Name)
	if err != nil {
		return err
	}
	a.printPortRows(env, "listen", last)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(a.portsPoll()):
		}
		cur, err := a.Backend.Ports(ctx, env.Name)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		opened, closed := backend.DiffPorts(last, cur)
		for _, p := range opened {
			a.printPortEvent(env, backend.PortEvent{Type: "port_opened", Ports: []backend.Port{p}})
		}
		for _, p := range closed {
			a.printPortEvent(env, backend.PortEvent{Type: "port_closed", Ports: []backend.Port{p}})
		}
		last = cur
	}
}
