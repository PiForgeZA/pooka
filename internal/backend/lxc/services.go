package lxc

import (
	"context"
	"fmt"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
	"github.com/PiForgeZA/pooka/internal/guest"
)

// Services run as systemd units inside the container (SPEC 19.1, ADR 0011). The
// guest package does the work through Exec; this file adds the http_port
// bookkeeping in the container description, which the proxy reads.

func (b *Backend) guestExec(name string) guest.Exec {
	return func(ctx context.Context, cmd []string, o backend.ExecOptions) (int, error) {
		return b.Exec(ctx, name, cmd, o)
	}
}

func (b *Backend) Services(ctx context.Context, name string) ([]backend.Service, error) {
	return guest.Services(ctx, b.guestExec(name))
}

// PutService writes the service, then records its http_port in the description
// when it has one.
func (b *Backend) PutService(ctx context.Context, name string, spec backend.ServiceSpec, wait time.Duration) (backend.Service, error) {
	svc, err := guest.PutService(ctx, b.guestExec(name), spec, wait)
	if err != nil {
		return backend.Service{}, err
	}
	// The description write (`pct set`) costs about 2 s; skip it when the
	// recorded port already matches.
	e, err := b.Get(ctx, name)
	if err != nil {
		return svc, fmt.Errorf("service %s is written and started, but recording its http_port failed: %w", spec.Name, err)
	}
	recorded := 0
	if e.HTTPPort != nil {
		recorded = *e.HTTPPort
	}
	switch {
	case spec.HTTPPort != 0 && spec.HTTPPort != recorded:
		port := spec.HTTPPort
		err = b.Update(ctx, name, backend.Settings{HTTPPort: &port})
	case spec.HTTPPort == 0 && recorded != 0:
		// The replaced definition may have held the port.
		if had, herr := b.serviceHeldPort(ctx, name, spec.Name); herr == nil && had {
			zero := 0
			err = b.Update(ctx, name, backend.Settings{HTTPPort: &zero})
		}
	}
	if err != nil {
		err = fmt.Errorf("service %s is written and started, but recording its http_port failed: %w", spec.Name, err)
	}
	return svc, err
}

// serviceHeldPort reports whether the recorded http_port belongs to no listed
// service other than svc, in which case svc held it.
func (b *Backend) serviceHeldPort(ctx context.Context, name, svc string) (bool, error) {
	svcs, err := guest.Services(ctx, b.guestExec(name))
	if err != nil {
		return false, err
	}
	for _, s := range svcs {
		if s.Name != svc && s.HTTPPort != 0 {
			return false, nil
		}
	}
	return true, nil
}

// DeleteService removes the service and clears the http_port when it held it.
func (b *Backend) DeleteService(ctx context.Context, name, svc string) error {
	svcs, err := guest.Services(ctx, b.guestExec(name))
	if err != nil {
		return err
	}
	heldPort := false
	for _, s := range svcs {
		if s.Name == svc && s.HTTPPort != 0 {
			heldPort = true
		}
	}
	if err := guest.DeleteService(ctx, b.guestExec(name), svc); err != nil {
		return err
	}
	if heldPort {
		zero := 0
		return b.Update(ctx, name, backend.Settings{HTTPPort: &zero})
	}
	return nil
}

func (b *Backend) ControlService(ctx context.Context, name, svc string, a backend.ServiceAction) (backend.Service, error) {
	return guest.ControlService(ctx, b.guestExec(name), svc, a)
}

func (b *Backend) ServiceLogs(ctx context.Context, name, svc string, opts backend.LogOptions, fn func(backend.LogLine)) error {
	return guest.ServiceLogs(ctx, b.guestExec(name), svc, opts, fn)
}
