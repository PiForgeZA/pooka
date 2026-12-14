package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// A kept exec survives the client leaving, shows in the list, takes an attach,
// and ends on kill.
func TestKeptSessionRoundTrip(t *testing.T) {
	c, _ := newClient(t)
	ctx := context.Background()

	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err := c.Exec(short, "dev1", []string{"sleep"}, backend.ExecOptions{Keep: 30 * time.Second})
	var d *backend.DetachedError
	if !errors.As(err, &d) || d.SessionID == "" {
		t.Fatalf("want DetachedError with an id, got %v", err)
	}

	ss, err := c.Sessions(ctx, "dev1")
	if err != nil || len(ss) != 1 || ss[0].ID != d.SessionID || ss[0].Command != "sleep" {
		t.Fatalf("sessions: %v %+v", err, ss)
	}

	short2, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	_, err = c.Attach(short2, "dev1", d.SessionID, backend.ExecOptions{})
	if !errors.As(err, &d) {
		t.Fatalf("attach: %v", err)
	}

	if err := c.KillSession(ctx, "dev1", d.SessionID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		ss, _ = c.Sessions(ctx, "dev1")
		if len(ss) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session still listed after kill: %+v", ss)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := c.KillSession(ctx, "dev1", "99"); !errors.Is(err, backend.ErrNotFound) && !strings.Contains(err.Error(), "not found") {
		t.Errorf("kill unknown: %v", err)
	}
}

// Without Keep a context end is an error, not a detach.
func TestExecWithoutKeepIsNotDetachable(t *testing.T) {
	c, _ := newClient(t)
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := c.Exec(short, "dev1", []string{"sleep"}, backend.ExecOptions{})
	var d *backend.DetachedError
	if errors.As(err, &d) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// Ctrl-\ in a TTY session with Keep detaches; the bytes before it still go out.
func TestTTYDetachKey(t *testing.T) {
	c, _ := newClient(t)
	ft := &fakeTerm{stdin: &slowReader{chunks: []string{"ab", "c\x1cZZ"}}, resize: make(chan struct{})}
	c.term = ft
	_, err := c.Exec(context.Background(), "dev1", []string{"sleep"}, backend.ExecOptions{TTY: true, Keep: time.Minute})
	var d *backend.DetachedError
	if !errors.As(err, &d) {
		t.Fatalf("got %v", err)
	}
	if !ft.restore {
		t.Error("terminal not restored after detach")
	}
}

// slowReader hands out one chunk per read and then blocks like a terminal.
type slowReader struct {
	chunks []string
}

func (r *slowReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		select {}
	}
	n := copy(p, r.chunks[0])
	r.chunks = r.chunks[1:]
	return n, nil
}

// Attach puts the terminal in raw mode only for a TTY session.
func TestAttachRawFollowsSession(t *testing.T) {
	c, _ := newClient(t)
	ctx := context.Background()
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err := c.Exec(short, "dev1", []string{"sleep"}, backend.ExecOptions{Keep: 30 * time.Second})
	var d *backend.DetachedError
	if !errors.As(err, &d) {
		t.Fatal(err)
	}
	ft := &fakeTerm{stdin: &slowReader{}, resize: make(chan struct{})}
	c.term = ft
	short2, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	if _, err := c.Attach(short2, "dev1", d.SessionID, backend.ExecOptions{TTY: true}); !errors.As(err, &d) {
		t.Fatal(err)
	}
	if ft.raw {
		t.Error("terminal went raw for a session without a TTY")
	}
	_ = c.KillSession(ctx, "dev1", d.SessionID)
}
