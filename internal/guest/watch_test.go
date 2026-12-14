package guest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Real output from an environment on 2026-12-14: write, chmod, mkdir, mv, rm.
const inotifyOut = `CREATE|/home/pooka/src/a.txt
MODIFY|/home/pooka/src/a.txt
CLOSE_WRITE,CLOSE|/home/pooka/src/a.txt
ATTRIB|/home/pooka/src/a.txt
CREATE,ISDIR|/home/pooka/src/sub/d
MOVED_FROM|/home/pooka/src/a.txt
MOVED_TO|/home/pooka/src/b.txt
DELETE|/home/pooka/src/b.txt
DELETE,ISDIR|/home/pooka/src/sub/d
OPEN|/home/pooka/src/other
`

func TestParseInotifyLine(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(inotifyOut), "\n") {
		ev, ok := parseInotifyLine(l, now)
		if !ok {
			got = append(got, "drop")
			continue
		}
		dir := ""
		if ev.IsDir {
			dir = "/"
		}
		got = append(got, ev.Event+" "+ev.Path+dir)
	}
	want := []string{
		"create /home/pooka/src/a.txt", "modify /home/pooka/src/a.txt", "modify /home/pooka/src/a.txt",
		"attrib /home/pooka/src/a.txt", "create /home/pooka/src/sub/d/", "rename /home/pooka/src/a.txt",
		"rename /home/pooka/src/b.txt", "delete /home/pooka/src/b.txt", "delete /home/pooka/src/sub/d/", "drop",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWatchFiles(t *testing.T) {
	f := &fakeExec{out: map[string]string{"inotifywait": inotifyOut}}
	var n int
	err := WatchFiles(context.Background(), f.exec, backend.WatchOptions{Paths: []string{"/home/pooka/src"}, Recursive: true}, func(backend.FileEvent) { n++ })
	// Exit 0 before the context ended means inotifywait lost its paths.
	if err == nil || !strings.Contains(err.Error(), "exited before") || n != 9 {
		t.Fatalf("%v n=%d", err, n)
	}
	want := "inotifywait -m -q -e create,modify,close_write,delete,moved_to,moved_from,attrib --format %e|%w%f -r -- /home/pooka/src"
	if strings.Join(f.calls[0], " ") != want || !f.roots[0] {
		t.Errorf("argv: %q", f.calls[0])
	}
	ctx, cancel := context.WithCancel(context.Background())
	f = &fakeExec{out: map[string]string{"inotifywait": inotifyOut}, onExec: cancel}
	if err := WatchFiles(ctx, f.exec, backend.WatchOptions{Paths: []string{"/x"}}, func(backend.FileEvent) {}); err != nil {
		t.Errorf("a cancelled watch is a normal end: %v", err)
	}
	f = &fakeExec{exit: map[string]int{"inotifywait": 137}}
	if err := WatchFiles(context.Background(), f.exec, backend.WatchOptions{Paths: []string{"/x"}}, func(backend.FileEvent) {}); err == nil || !strings.Contains(err.Error(), "signal 9") {
		t.Errorf("killed: %v", err)
	}
	f = &fakeExec{out: map[string]string{"inotifywait": "CREATE|/" + strings.Repeat("a", 2<<20) + "\n"}}
	if err := WatchFiles(context.Background(), f.exec, backend.WatchOptions{Paths: []string{"/x"}}, func(backend.FileEvent) {}); err == nil || !strings.Contains(err.Error(), "line too long") {
		t.Errorf("long line: %v", err)
	}

	f = &fakeExec{exit: map[string]int{"inotifywait": 127}, err: map[string]string{"inotifywait": "sh: inotifywait: not found"}}
	err = WatchFiles(context.Background(), f.exec, backend.WatchOptions{Paths: []string{"/x"}}, func(backend.FileEvent) {})
	if !errors.Is(err, backend.ErrInvalid) || !strings.Contains(err.Error(), "inotify-tools") {
		t.Errorf("missing tool: %v", err)
	}
	f = &fakeExec{exit: map[string]int{"inotifywait": 1}, err: map[string]string{"inotifywait": "Couldn't watch /nope: No such file or directory"}}
	if err := WatchFiles(context.Background(), f.exec, backend.WatchOptions{Paths: []string{"/nope"}}, func(backend.FileEvent) {}); err == nil || !strings.Contains(err.Error(), "No such file") {
		t.Errorf("bad path: %v", err)
	}
	for _, o := range []backend.WatchOptions{{}, {Paths: []string{"src"}}} {
		if err := WatchFiles(context.Background(), f.exec, o, nil); !errors.Is(err, backend.ErrInvalid) {
			t.Errorf("%+v: %v", o, err)
		}
	}
}
