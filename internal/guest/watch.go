package guest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// WatchFiles streams inotifywait events for the paths until ctx ends, which is
// the normal end (SPEC 19.4). It runs as root inside the environment through
// exec; ADR 0006 ends inotifywait with the exec.
func WatchFiles(ctx context.Context, exec Exec, opts backend.WatchOptions, fn func(backend.FileEvent)) error {
	if len(opts.Paths) == 0 {
		return backend.InvalidError("watch: no paths given")
	}
	for _, p := range opts.Paths {
		if !strings.HasPrefix(p, "/") {
			return backend.InvalidError("watch: path must be absolute: " + p)
		}
	}
	cmd := []string{"inotifywait", "-m", "-q", "-e", "create,modify,close_write,delete,moved_to,moved_from,attrib", "--format", "%e|%w%f"}
	if opts.Recursive {
		cmd = append(cmd, "-r")
	}
	cmd = append(cmd, "--")
	cmd = append(cmd, opts.Paths...)

	pr, pw := io.Pipe()
	var errb bytes.Buffer
	done := make(chan error, 1)
	go func() {
		code, err := exec(ctx, cmd, backend.ExecOptions{Stdout: pw, Stderr: &errb, Root: true})
		if err == nil && ctx.Err() == nil {
			msg := strings.TrimSpace(errb.String())
			switch {
			case code == 127 || strings.Contains(msg, "not found"):
				err = backend.InvalidError("inotifywait is not installed in the environment; install the inotify-tools package")
			case code == 0:
				// Exit 0 before the client left is not a normal end for -m.
				err = errors.New("watch ended: inotifywait exited before the client disconnected; the watched paths may be gone")
			case msg != "":
				err = fmt.Errorf("inotifywait: %s", msg)
			case code > 128:
				err = fmt.Errorf("watch ended: inotifywait was killed (signal %d); the environment may have stopped", code-128)
			default:
				err = fmt.Errorf("inotifywait exited %d", code)
			}
		}
		pw.CloseWithError(err)
		done <- err
	}()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ev, ok := parseInotifyLine(sc.Text(), time.Now()); ok {
			fn(ev)
		}
	}
	pr.CloseWithError(sc.Err())
	err := <-done
	if ctx.Err() != nil {
		return nil
	}
	if sc.Err() != nil {
		return fmt.Errorf("inotify line too long: %w", sc.Err())
	}
	return err
}

// parseInotifyLine reads one `--format %e|%w%f` line, such as
// `CLOSE_WRITE,CLOSE|/home/pooka/src/a.txt`. Events the API does not name are
// dropped. MOVED_FROM and MOVED_TO are rename.
func parseInotifyLine(line string, now time.Time) (backend.FileEvent, bool) {
	flags, p, ok := strings.Cut(line, "|")
	if !ok || p == "" {
		return backend.FileEvent{}, false
	}
	ev := backend.FileEvent{Path: p, Time: now.UTC()}
	for _, f := range strings.Split(flags, ",") {
		switch f {
		case "ISDIR":
			ev.IsDir = true
		case "CREATE":
			ev.Event = "create"
		case "MODIFY", "CLOSE_WRITE":
			ev.Event = "modify"
		case "DELETE":
			ev.Event = "delete"
		case "MOVED_FROM", "MOVED_TO":
			ev.Event = "rename"
		case "ATTRIB":
			ev.Event = "attrib"
		}
	}
	return ev, ev.Event != ""
}
