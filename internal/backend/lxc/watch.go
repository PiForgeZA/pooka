package lxc

import (
	"context"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/guest"
)

// WatchFiles streams inotify events from inside the container (SPEC 19.4).
func (b *Backend) WatchFiles(ctx context.Context, name string, opts backend.WatchOptions, fn func(backend.FileEvent)) error {
	return guest.WatchFiles(ctx, b.guestExec(name), opts, fn)
}
