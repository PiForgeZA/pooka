package backend

import (
	"context"
	"errors"
	"time"
)

// Exec sessions (SPEC 19.2) live in the daemon's memory, so they are not part
// of the Backend interface. The daemon client implements SessionBackend; the
// CLI type-asserts for it and refuses over SSH.

// Session is one exec kept by the daemon.
type Session struct {
	ID      string
	Command string
	Workdir string
	TTY     bool
	// Active is true while a client is attached or output arrived in the last
	// 10 seconds.
	Active  bool
	Created time.Time
}

// SessionBackend lists, kills and attaches to exec sessions.
type SessionBackend interface {
	Sessions(ctx context.Context, name string) ([]Session, error)
	KillSession(ctx context.Context, name, id string) error
	// Attach joins session id with the local terminal when opts.TTY is set, or
	// opts.Stdin and opts.Stdout otherwise, and returns the exit code when the
	// process ends.
	Attach(ctx context.Context, name, id string, opts ExecOptions) (int, error)
}

// DetachedError reports that the client left a kept session on purpose
// (Ctrl-\ in a TTY, or the context ended with Keep set). The process runs on.
type DetachedError struct {
	SessionID string
}

func (e *DetachedError) Error() string {
	return "detached from session " + e.SessionID
}

// ErrNeedsDaemon means the command exists only over the daemon transport.
var ErrNeedsDaemon = errors.New("this command needs the daemon transport: set daemon_url in the config or pass --transport daemon")
