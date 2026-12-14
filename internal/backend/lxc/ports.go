package lxc

import (
	"context"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/guest"
)

// Ports lists the TCP listeners inside the container (SPEC 19.3).
func (b *Backend) Ports(ctx context.Context, name string) ([]backend.Port, error) {
	return guest.Ports(ctx, b.guestExec(name))
}
