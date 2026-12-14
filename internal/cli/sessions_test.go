package cli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// sessionFake is a daemon-like backend: it implements backend.SessionBackend.
type sessionFake struct {
	*fakeBackend
	keep time.Duration
}

func (f *sessionFake) Exec(ctx context.Context, name string, cmd []string, o backend.ExecOptions) (int, error) {
	f.keep = o.Keep
	if o.Keep > 0 {
		return -1, &backend.DetachedError{SessionID: "7"}
	}
	return f.fakeBackend.Exec(ctx, name, cmd, o)
}

func (f *sessionFake) Sessions(_ context.Context, name string) ([]backend.Session, error) {
	f.rec("sessions " + name)
	return []backend.Session{{ID: "7", Command: "bash -l", TTY: true, Active: true, Created: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}}, nil
}

func (f *sessionFake) KillSession(_ context.Context, name, id string) error {
	f.rec("kill " + name + " " + id)
	if id == "99" {
		return backend.NotFoundError("session not found")
	}
	return nil
}

func (f *sessionFake) Attach(_ context.Context, name, id string, o backend.ExecOptions) (int, error) {
	f.rec("attach " + name + " " + id + boolTag(" tty", o.TTY))
	return 3, nil
}

func TestSessionsCommands(t *testing.T) {
	fb := &sessionFake{fakeBackend: &fakeBackend{}}
	a, out, errb := newApp(fb.fakeBackend, "", "")
	a.Backend = fb

	if code := a.Execute(context.Background(), []string{"exec", "dev1", "--keep", "10m", "--", "make"}); code != 0 {
		t.Fatalf("exec --keep: %d %s", code, errb)
	}
	if fb.keep != 10*time.Minute || !strings.Contains(errb.String(), "pooka attach dev1 7") {
		t.Errorf("keep=%s stderr=%q", fb.keep, errb)
	}

	out.Reset()
	if code := a.Execute(context.Background(), []string{"sessions", "ls", "dev1"}); code != 0 {
		t.Fatalf("ls: %d %s", code, errb)
	}
	if !strings.Contains(out.String(), "7") || !strings.Contains(out.String(), "bash -l") || !strings.Contains(out.String(), "ACTIVE") {
		t.Errorf("ls: %q", out)
	}

	out.Reset()
	if code := a.Execute(context.Background(), []string{"attach", "dev1", "7"}); code != 3 {
		t.Fatalf("attach must return the exit code: %d %s", code, errb)
	}
	if last := fb.calls[len(fb.calls)-1]; last != "attach dev1 7 tty" {
		t.Errorf("attach call: %q", last)
	}

	if code := a.Execute(context.Background(), []string{"sessions", "kill", "dev1", "7"}); code != 0 || !strings.Contains(out.String(), "session 7 killed") {
		t.Errorf("kill: %d %q", code, out)
	}
	errb.Reset()
	if code := a.Execute(context.Background(), []string{"sessions", "kill", "dev1", "99"}); code == 0 || !strings.Contains(errb.String(), "not found") {
		t.Errorf("kill unknown: %d %q", code, errb)
	}
}

// Over SSH the backend has no sessions; every session command and --keep say so.
func TestSessionsNeedDaemon(t *testing.T) {
	fb := &fakeBackend{}
	a, _, errb := newApp(fb, "", "")
	for _, args := range [][]string{
		{"sessions", "ls", "dev1"},
		{"sessions", "kill", "dev1", "1"},
		{"attach", "dev1", "1"},
		{"exec", "dev1", "--keep", "1m", "--", "true"},
		{"console", "dev1", "--keep", "1m"},
	} {
		errb.Reset()
		if code := a.Execute(context.Background(), args); code == 0 || !strings.Contains(errb.String(), "daemon transport") {
			t.Errorf("%v: code=%d stderr=%q", args, code, errb)
		}
	}
	if len(fb.calls) != 0 {
		t.Errorf("nothing must reach the backend: %v", fb.calls)
	}
	// Without --keep, exec over SSH works as before.
	if code := a.Execute(context.Background(), []string{"exec", "dev1", "--", "true"}); code != 0 {
		t.Errorf("plain exec: %d %s", code, errb)
	}
	var d *backend.DetachedError
	if errors.As(a.finishExec("dev1", 0, &backend.DetachedError{}), &d) {
		t.Error("a detach must not be returned as an error")
	}
}
