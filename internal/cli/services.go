package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// pooka services: SPEC 19.1.

func (a *App) servicesCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "services",
		Aliases: []string{"service", "svc"},
		Short:   "Manage services that start at boot and restart on exit",
	}
	c.AddCommand(a.servicesLsCmd(), a.servicesCreateCmd(), a.servicesRmCmd(),
		a.servicesControlCmd("start", "Start a service"),
		a.servicesControlCmd("stop", "Stop a service until the next start or boot"),
		a.servicesControlCmd("restart", "Restart a service"),
		a.servicesLogsCmd())
	return c
}

func (a *App) servicesLsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "ls [name]",
		Aliases: []string{"list"},
		Short:   "List services with their state",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			svcs, err := a.Backend.Services(cmd.Context(), name)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "SERVICE\tSTATUS\tPID\tHTTP\tNEEDS\tCOMMAND")
			for _, s := range svcs {
				status := s.State.Status
				if s.State.Error != "" {
					status += ": " + s.State.Error
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, status, orDash(zeroDash(s.State.PID)), orDash(zeroDash(s.HTTPPort)), orDash(strings.Join(s.Needs, ",")), strings.Join(append([]string{s.Cmd}, s.Args...), " "))
			}
			return w.Flush()
		},
	}
	addNameFlag(c)
	return c
}

func zeroDash(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// envAndService resolves "[name] <svc>" before an optional "--".
func (a *App) envAndService(cmd *cobra.Command, args []string) (name, svc string, rest []string, err error) {
	dash := cmd.ArgsLenAtDash()
	head := args
	if dash >= 0 {
		head, rest = args[:dash], args[dash:]
	}
	switch {
	case len(head) == 2:
		return head[0], head[1], rest, nil
	case len(head) == 1:
		name, _, err = a.envName(cmd, nil)
		return name, head[0], rest, err
	}
	return "", "", nil, errors.New("give a service name: pooka services " + cmd.Name() + " [env] <service>")
}

func (a *App) servicesCreateCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "create [name] <service> [flags] -- <cmd> [args...]",
		Short: "Create or replace a service and start it",
		RunE: func(cmd *cobra.Command, args []string) error {
			name, svc, rest, err := a.envAndService(cmd, args)
			if err != nil {
				return err
			}
			if len(rest) == 0 {
				return errors.New("no command given; use: pooka services create <env> <service> -- <cmd> [args...]")
			}
			needs, _ := cmd.Flags().GetString("needs")
			port, _ := cmd.Flags().GetInt("http-port")
			envs, _ := cmd.Flags().GetStringArray("env")
			dir, _ := cmd.Flags().GetString("dir")
			wait, _ := cmd.Flags().GetDuration("duration")
			spec := backend.ServiceSpec{Name: svc, Cmd: rest[0], Args: rest[1:], Dir: dir, HTTPPort: port, Needs: []string{}}
			if needs != "" {
				spec.Needs = strings.Split(needs, ",")
			}
			for _, kv := range envs {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--env %q: use KEY=VALUE", kv)
				}
				if spec.Env == nil {
					spec.Env = map[string]string{}
				}
				spec.Env[k] = v
			}
			out, err := a.Backend.PutService(cmd.Context(), name, spec, wait)
			if err != nil {
				return err
			}
			return a.printServiceState(out)
		},
	}
	addNameFlag(c)
	c.Flags().String("needs", "", "services to start first, comma separated")
	c.Flags().Int("http-port", 0, "route the environment URL to this port instead of 8080")
	c.Flags().StringArray("env", nil, "environment variable KEY=VALUE (repeatable)")
	c.Flags().String("dir", "", "working directory (default /home/pooka)")
	c.Flags().Duration("duration", 5*time.Second, "how long to wait for the service to run")
	return c
}

func (a *App) printServiceState(s backend.Service) error {
	line := s.Name + ": " + s.State.Status
	if s.State.PID != 0 {
		line += " (pid " + strconv.Itoa(s.State.PID) + ")"
	}
	if s.State.Error != "" {
		line += ": " + s.State.Error
	}
	fmt.Fprintln(a.Out, line)
	if s.State.Status == "failed" {
		return errors.New("service " + s.Name + " is not running; see `pooka services logs " + s.Name + "`")
	}
	return nil
}

func (a *App) servicesRmCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "rm [name] <service>",
		Aliases: []string{"delete"},
		Short:   "Stop and remove a service",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, svc, _, err := a.envAndService(cmd, args)
			if err != nil {
				return err
			}
			return a.Backend.DeleteService(cmd.Context(), name, svc)
		},
	}
	addNameFlag(c)
	return c
}

func (a *App) servicesControlCmd(op, short string) *cobra.Command {
	c := &cobra.Command{
		Use:   op + " [name] <service>",
		Short: short,
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, svc, _, err := a.envAndService(cmd, args)
			if err != nil {
				return err
			}
			out, err := a.Backend.ControlService(cmd.Context(), name, svc, backend.ServiceAction{Op: op})
			if err != nil {
				return err
			}
			out.Name = svc
			return a.printServiceState(out)
		},
	}
	addNameFlag(c)
	return c
}

func (a *App) servicesLogsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "logs [name] <service>",
		Short: "Show a service's log",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, svc, _, err := a.envAndService(cmd, args)
			if err != nil {
				return err
			}
			lines, _ := cmd.Flags().GetInt("lines")
			follow, _ := cmd.Flags().GetBool("follow")
			opts := backend.LogOptions{Lines: lines}
			if follow {
				opts.Follow = 24 * time.Hour
			}
			return a.Backend.ServiceLogs(cmd.Context(), name, svc, opts, func(l backend.LogLine) {
				out := a.Out
				if l.Stream == "stderr" {
					out = a.Err
				}
				fmt.Fprint(out, l.Data)
			})
		},
	}
	addNameFlag(c)
	c.Flags().IntP("lines", "l", 0, "show only the last N lines (default all)")
	c.Flags().BoolP("follow", "f", false, "keep showing new lines until Ctrl-C (up to 24 h)")
	return c
}
