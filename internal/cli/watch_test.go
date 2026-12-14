package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

func (f *fakeBackend) WatchFiles(_ context.Context, name string, o backend.WatchOptions, fn func(backend.FileEvent)) error {
	f.rec("watch " + name + " " + strings.Join(o.Paths, ",") + boolTag(" recursive", o.Recursive))
	fn(backend.FileEvent{Event: "create", Path: "/home/pooka/src/a.txt", Time: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)})
	fn(backend.FileEvent{Event: "delete", Path: "/home/pooka/src/d", IsDir: true, Time: time.Date(2026, 12, 14, 10, 0, 1, 0, time.UTC)})
	return nil
}

func TestWatchCommand(t *testing.T) {
	fb := &fakeBackend{}
	a, out, errb := newApp(fb, "", "")
	if code := a.Execute(context.Background(), []string{"watch", "dev1", "src", "/etc/hosts", "--no-recursive"}); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if fb.calls[0] != "watch dev1 /home/pooka/src,/etc/hosts" {
		t.Errorf("call: %q", fb.calls[0])
	}
	s := out.String()
	if !strings.Contains(s, "create  /home/pooka/src/a.txt") || !strings.Contains(s, "delete  /home/pooka/src/d/") {
		t.Errorf("output:\n%s", s)
	}
	fb.calls = nil
	if code := a.Execute(context.Background(), []string{"watch", "dev1", "src"}); code != 0 || fb.calls[0] != "watch dev1 /home/pooka/src recursive" {
		t.Errorf("default recursive: %d %v", code, fb.calls)
	}
	errb.Reset()
	if code := a.Execute(context.Background(), []string{"watch", "dev1"}); code == 0 || !strings.Contains(errb.String(), "path") {
		t.Errorf("no path: %d %s", code, errb)
	}
}
