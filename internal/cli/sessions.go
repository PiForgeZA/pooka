package cli

import (
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Exec sessions (SPEC 19.2) exist only over the daemon transport, which keeps
// them in memory. The SSH transport refuses with one line.

// sessionBackend returns the session methods of the active backend, or
// ErrNeedsDaemon over SSH.
func (a *App) sessionBackend() (backend.SessionBackend, error) {
	sb, ok := a.Backend.(backend.SessionBackend)
	if !ok {
		return nil, backend.ErrNeedsDaemon
	}
	return sb, nil
}

// addKeepFlag adds --keep to exec and console.
func addKeepFlag(c *cobra.Command) {
	c.Flags().Duration("keep", 0, "keep the process running for this long after the client disconnects; Ctrl-\\ detaches a TTY session (daemon transport only)")
}

// keepFrom reads --keep and checks the transport supports it.
func (a *App) keepFrom(cmd *cobra.Command) (time.Duration, error) {
	keep, _ := cmd.Flags().GetDuration("keep")
	if keep < 0 {
		return 0, errors.New("--keep must be a positive duration")
	}
	if keep > 0 {
		if _, err := a.sessionBackend(); err != nil {
			return 0, fmt.Errorf("--keep: %w", err)
		}
	}
	return keep, nil
}

// finishExec maps an exec result to the command's error. A detach is not an
// error: it prints how to come back.
func (a *App) finishExec(name string, code int, err error) error {
	var d *backend.DetachedError
	if errors.As(err, &d) {
		if d.SessionID == "" {
			fmt.Fprintln(a.Err, "detached; the session keeps running. List it with: pooka sessions ls", name)
		} else {
			fmt.Fprintf(a.Err, "detached from session %s; it keeps running. Reattach with: pooka attach %s %s\n", d.SessionID, name, d.SessionID)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCodeError(code)
	}
	return nil
}

func (a *App) sessionsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "sessions",
		Aliases: []string{"session"},
		Short:   "List or kill exec sessions kept by the daemon",
	}
	ls := &cobra.Command{
		Use:     "ls [name]",
		Aliases: []string{"list"},
		Short:   "List the exec sessions of an environment",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			sb, err := a.sessionBackend()
			if err != nil {
				return err
			}
			sessions, err := sb.Sessions(cmd.Context(), name)
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(a.Out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tACTIVE\tTTY\tCREATED\tCOMMAND")
			for _, s := range sessions {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.ID, yesNo(s.Active), yesNo(s.TTY), s.Created.Local().Format("2006-01-02 15:04"), s.Command)
			}
			return w.Flush()
		},
	}
	addNameFlag(ls)
	kill := &cobra.Command{
		Use:   "kill <name> <id>",
		Short: "End the process of an exec session",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rest, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			if len(rest) != 1 {
				return errors.New("give the session id: pooka sessions kill <name> <id>")
			}
			sb, err := a.sessionBackend()
			if err != nil {
				return err
			}
			if err := sb.KillSession(cmd.Context(), name, rest[0]); err != nil {
				return err
			}
			fmt.Fprintf(a.Out, "session %s killed\n", rest[0])
			return nil
		},
	}
	addNameFlag(kill)
	c.AddCommand(ls, kill)
	return c
}

func (a *App) attachCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "attach <name> <id>",
		Short: "Attach to an exec session kept by the daemon; Ctrl-\\ detaches again",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rest, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			if len(rest) != 1 {
				return errors.New("give the session id: pooka attach <name> <id>")
			}
			sb, err := a.sessionBackend()
			if err != nil {
				return err
			}
			tty, _ := cmd.Flags().GetBool("tty")
			opts := backend.ExecOptions{TTY: tty}
			if !tty {
				opts.Stdin, opts.Stdout, opts.Stderr = a.In, a.Out, a.Err
			}
			code, err := sb.Attach(cmd.Context(), name, rest[0], opts)
			return a.finishExec(name, code, err)
		},
	}
	addNameFlag(c)
	c.Flags().BoolP("tty", "t", true, "use the local terminal; it goes raw only when the session has a TTY. --tty=false relays stdin and stdout as is")
	return c
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
