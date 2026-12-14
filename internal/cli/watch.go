package cli

import (
	"errors"
	"fmt"
	"path"

	"github.com/spf13/cobra"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// pooka watch <name> <path>... [--no-recursive] (SPEC 19.4). A relative path
// is under /home/pooka. One line per event until Ctrl-C.
func (a *App) watchCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "watch <name> <path>...",
		Short: "Print file changes under paths inside an environment until Ctrl-C",
		Long: `Streams create, modify, delete, rename and attrib events for the paths. A
relative path is under /home/pooka. The first argument is the environment name;
with an active environment from "pooka use", pass it as -n <name>.`,
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rest, err := a.envName(cmd, args)
			if err != nil {
				return err
			}
			if len(rest) == 0 {
				return errors.New("give at least one path: pooka watch <name> <path>...")
			}
			noRec, _ := cmd.Flags().GetBool("no-recursive")
			opts := backend.WatchOptions{Recursive: !noRec}
			for _, p := range rest {
				if !path.IsAbs(p) {
					p = path.Join("/home/pooka", p)
				}
				opts.Paths = append(opts.Paths, path.Clean(p))
			}
			return a.Backend.WatchFiles(cmd.Context(), name, opts, func(ev backend.FileEvent) {
				dir := ""
				if ev.IsDir {
					dir = "/"
				}
				fmt.Fprintf(a.Out, "%s %-7s %s%s\n", ev.Time.Local().Format("15:04:05"), ev.Event, ev.Path, dir)
			})
		},
	}
	addNameFlag(c)
	c.Flags().Bool("no-recursive", false, "watch only the paths themselves, not their subdirectories")
	return c
}
