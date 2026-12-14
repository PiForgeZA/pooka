package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func TestWatchFiles(t *testing.T) {
	c, fb := newClient(t)
	fb.FileEvents = []backend.FileEvent{{Event: "modify", Path: "/home/pooka/x", Time: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []backend.FileEvent
	err := c.WatchFiles(ctx, "dev1", backend.WatchOptions{Paths: []string{"/home/pooka"}, Recursive: true}, func(ev backend.FileEvent) {
		got = append(got, ev)
		cancel()
	})
	if err != nil || len(got) != 1 || got[0].Event != "modify" || got[0].Path != "/home/pooka/x" || !got[0].Time.Equal(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("%v %+v", err, got)
	}
	if !strings.Contains(strings.Join(fb.Calls, "\n"), "watch dev1 /home/pooka recursive=true") {
		t.Errorf("calls: %v", fb.Calls)
	}
	fb.WatchErr = backend.InvalidError("inotifywait is not installed in the environment; install the inotify-tools package")
	err = c.WatchFiles(context.Background(), "dev1", backend.WatchOptions{Paths: []string{"/x"}}, func(backend.FileEvent) {})
	if err == nil || !strings.Contains(err.Error(), "inotify-tools") {
		t.Errorf("error event: %v", err)
	}
	if err := c.WatchFiles(context.Background(), "dev2", backend.WatchOptions{Paths: []string{"/x"}}, nil); err == nil {
		t.Error("stopped environment must fail")
	}
}
