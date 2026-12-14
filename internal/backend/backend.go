// Package backend defines the interface between pooka commands and a hypervisor.
package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/PiForgeZA/pooka/internal/host"
)

// Env is one managed environment.
type Env struct {
	Name    string
	VMID    int
	Node    string
	Status  string // running, stopped
	IP      string // empty when stopped or unknown
	URL     string // https://<name>-<org>.<domain>; empty when no proxy serves it
	Created time.Time
	Settings
}

// Settings are the per-environment fields that live in the container description
// (ADR 0008, 0009). In an Update, an empty or nil field keeps the current value.
type Settings struct {
	URLAuth     string         // "sprite" (token holders only) or "public"; "" means sprite
	IdleTimeout *time.Duration // nil means the daemon default; 0 means never stop
	// HTTPPort is the port the proxy forwards to instead of 8080, set by the one
	// service that carries http_port (SPEC 19.1). nil keeps; 0 clears.
	HTTPPort *int
}

// ValidateURLAuth checks an auth value. "" is allowed and means "keep".
func ValidateURLAuth(v string) error {
	if v == "" || v == "sprite" || v == "public" {
		return nil
	}
	return fmt.Errorf("invalid url auth %q: use sprite or public", v)
}

// Checkpoint is one saved filesystem state.
type Checkpoint struct {
	ID      string
	Time    time.Time
	Comment string
}

// CreateOptions control a new environment.
type CreateOptions struct {
	Cores     int
	MemoryMB  int
	DiskGB    int
	SSHPubKey string // contents of the public key, may be empty
	// IdleTimeout, when set, becomes the environment's own idle timeout. nil
	// leaves the daemon default in force.
	IdleTimeout *time.Duration
}

// ExecOptions control a command inside an environment.
type ExecOptions struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	TTY    bool      // attach the local terminal (CLI use)
	PTY    *host.PTY // run under a pseudo-terminal driven by Stdin and Stdout (daemon use)
	Root   bool
	Dir    string
	Env    []string // KEY=VALUE, exported before the command runs
	// Keep is max_run_after_disconnect (SPEC 19.2): how long the daemon keeps
	// the process after the client leaves. Daemon transport only.
	Keep time.Duration
}

// Backend manages environments on one hypervisor type.
type Backend interface {
	Create(ctx context.Context, name string, opts CreateOptions) (Env, error)
	List(ctx context.Context) ([]Env, error)
	Get(ctx context.Context, name string) (Env, error)
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Destroy(ctx context.Context, name string) error
	Exec(ctx context.Context, name string, cmd []string, opts ExecOptions) (int, error)
	Push(ctx context.Context, name, local, remote string) error
	Pull(ctx context.Context, name, remote, local string) error
	Checkpoint(ctx context.Context, name, comment string) (Checkpoint, error)
	ListCheckpoints(ctx context.Context, name string) ([]Checkpoint, error)
	DeleteCheckpoint(ctx context.Context, name, id string) error
	Restore(ctx context.Context, name, id string) error
	// Update writes the given settings. Empty or nil fields keep their value.
	Update(ctx context.Context, name string, s Settings) error

	// Services, phase 4 (SPEC 19.1). A service is a command the environment
	// starts at boot and restarts when it exits.
	Services(ctx context.Context, name string) ([]Service, error)
	// PutService creates or replaces a service and starts it, then waits up to
	// wait for it to be running or failed.
	PutService(ctx context.Context, name string, spec ServiceSpec, wait time.Duration) (Service, error)
	DeleteService(ctx context.Context, name, svc string) error
	// ControlService runs a ServiceAction and returns the state afterwards.
	ControlService(ctx context.Context, name, svc string, action ServiceAction) (Service, error)
	// ServiceLogs calls fn for each log line until the lines run out, the follow
	// time passes, or ctx ends.
	ServiceLogs(ctx context.Context, name, svc string, opts LogOptions, fn func(LogLine)) error
	// Ports lists the TCP listeners inside the environment (SPEC 19.3).
	Ports(ctx context.Context, name string) ([]Port, error)
	// WatchFiles streams file events under the paths until ctx ends, which is
	// the normal end (SPEC 19.4).
	WatchFiles(ctx context.Context, name string, opts WatchOptions, fn func(FileEvent)) error
}

// ServiceSpec is a service definition, the Sprites ServiceRequest plus the name.
// It is also the JSON stored inside the environment.
type ServiceSpec struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env,omitempty"`
	Dir      string            `json:"dir,omitempty"`
	Needs    []string          `json:"needs"`
	HTTPPort int               `json:"http_port,omitempty"`
}

// ServiceState is the runtime state of a service.
type ServiceState struct {
	Status    string // stopped, starting, running, stopping, failed
	PID       int    // when running
	StartedAt time.Time
	ExitCode  int    // of the last run, when it ended
	Error     string // when failed
}

// Service is a definition with its state.
type Service struct {
	ServiceSpec
	State ServiceState
}

// ServiceAction is what ControlService does.
type ServiceAction struct {
	Op     string // start, stop, restart, signal
	Signal string // for signal: TERM, HUP, ...
}

// ValidateServiceAction checks an action.
func ValidateServiceAction(a ServiceAction) error {
	switch a.Op {
	case "start", "stop", "restart":
		return nil
	case "signal":
		if !signalRe.MatchString(a.Signal) {
			return InvalidError(fmt.Sprintf("invalid signal %q", a.Signal))
		}
		return nil
	}
	return InvalidError(fmt.Sprintf("unknown service action %q", a.Op))
}

var signalRe = regexp.MustCompile(`^(SIG)?[A-Z][A-Z0-9]{1,10}$|^[0-9]{1,2}$`)

// LogOptions select service log lines.
type LogOptions struct {
	Lines    int           // past lines to return; 0 means all
	Follow   time.Duration // keep streaming new lines this long; 0 returns at once
	SinceNow bool          // skip past lines; with Follow, stream only new ones
}

// LogLine is one service log line.
type LogLine struct {
	Time   time.Time
	Stream string // stdout or stderr
	Data   string
}

// ValidateServiceSpec checks a definition. The name follows the environment
// name rule. Values must not contain newlines: they go into a unit file.
func ValidateServiceSpec(s ServiceSpec) error {
	if err := ValidateName(s.Name); err != nil {
		return InvalidError("service: " + err.Error())
	}
	if s.Cmd == "" {
		return InvalidError("service " + s.Name + ": cmd is required")
	}
	for _, v := range append(append([]string{s.Cmd, s.Dir}, s.Args...), s.Needs...) {
		if strings.ContainsAny(v, "\n\r") {
			return InvalidError("service " + s.Name + ": newline in a value")
		}
	}
	for k, v := range s.Env {
		if !envKeyRe.MatchString(k) {
			return InvalidError(fmt.Sprintf("service %s: invalid environment key %q", s.Name, k))
		}
		if strings.ContainsAny(v, "\n\r") {
			return InvalidError("service " + s.Name + ": newline in env " + k)
		}
	}
	if s.Dir != "" && !strings.HasPrefix(s.Dir, "/") {
		return InvalidError("service " + s.Name + ": dir must be an absolute path")
	}
	for _, n := range s.Needs {
		if err := ValidateName(n); err != nil {
			return InvalidError("service " + s.Name + ": needs: " + err.Error())
		}
		if n == s.Name {
			return InvalidError("service " + s.Name + " cannot need itself")
		}
	}
	if s.HTTPPort < 0 || s.HTTPPort > 65535 {
		return InvalidError(fmt.Sprintf("service %s: http_port %d out of range", s.Name, s.HTTPPort))
	}
	return nil
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ErrNotFound means no environment has the given name.
var ErrNotFound = errors.New("environment not found")

// ErrExists means an environment with the name exists.
var ErrExists = errors.New("environment already exists")

// ErrInvalid means the request cannot be served as given. The daemon answers 400.
var ErrInvalid = errors.New("invalid request")

// sentinelError keeps a message verbatim and matches one sentinel for
// errors.Is, so a user sees "service web is needed by err" and not the
// sentinel's text behind it.
type sentinelError struct {
	msg string
	is  error
}

func (e sentinelError) Error() string        { return e.msg }
func (e sentinelError) Is(target error) bool { return target == e.is }

// NotFoundError returns an error with msg that matches ErrNotFound.
func NotFoundError(msg string) error { return sentinelError{msg, ErrNotFound} }

// ConflictError returns an error with msg that matches ErrExists.
func ConflictError(msg string) error { return sentinelError{msg, ErrExists} }

// InvalidError returns an error with msg that matches ErrInvalid.
func InvalidError(msg string) error { return sentinelError{msg, ErrInvalid} }

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidateName enforces SPEC section 9 step 1.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid name %q: use lowercase letters, digits and hyphens, max 32 characters", name)
	}
	return nil
}
