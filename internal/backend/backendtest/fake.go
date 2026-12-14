// Package backendtest holds an in-memory Backend for unit tests. The daemon tests
// serve it; the httpapi tests drive the daemon that serves it. No host is needed.
package backendtest

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/PiForgeZA/pooka/internal/backend"
)

// Fake is an in-memory Backend. Exec echoes stdin, prints its args and env, and
// returns 7 for the command "exit". Every mutating call lands in Calls. The
// methods are safe for concurrent use, as the proxy and daemon tests call them
// from several request goroutines; read the fields after the requests finish.
type Fake struct {
	mu      sync.Mutex
	Envs    map[string]backend.Env
	Cps     map[string][]backend.Checkpoint
	Calls   []string
	Created backend.CreateOptions // options of the last Create
	Root    []bool                // Root flag of each Exec, parallel to its Calls entry
	Pushed  map[string]string     // remote path -> contents written by Exec "cat > f"
	// Established names the environments where the Exec of `ss` reports an
	// established TCP connection, for idle-stop tests.
	Established map[string]bool
	// StartErr makes Start fail for a name, for wake-race tests.
	StartErr map[string]error
	// Gets counts Get calls per name, for cache tests. Get is not in Calls.
	Gets map[string]int
	// Svcs holds the service definitions per environment, in creation
	// order. A service is "running" with PID 100+index once put.
	Svcs map[string][]backend.Service
	// Logs are the lines ServiceLogs streams for every service.
	Logs []backend.LogLine
	// Listeners is what Ports reports per environment; tests change it between
	// polls. PortsErr makes Ports fail for a name.
	Listeners map[string][]backend.Port
	PortsErr  map[string]error
	// FileEvents are what WatchFiles emits, then it blocks until ctx ends and
	// sets WatchEnded. WatchErr makes it fail instead.
	FileEvents []backend.FileEvent
	WatchErr   error
	WatchEnded bool
}

// Mu exposes the lock for tests that read fields the fake sets from goroutines.
func (f *Fake) Mu() *sync.Mutex { return &f.mu }

func (f *Fake) WatchFiles(ctx context.Context, name string, o backend.WatchOptions, fn func(backend.FileEvent)) error {
	f.mu.Lock()
	if _, ok := f.Envs[name]; !ok {
		f.mu.Unlock()
		return backend.ErrNotFound
	}
	f.Calls = append(f.Calls, fmt.Sprintf("watch %s %s recursive=%v", name, strings.Join(o.Paths, " "), o.Recursive))
	events, werr := f.FileEvents, f.WatchErr
	f.mu.Unlock()
	if werr != nil {
		return werr
	}
	for _, ev := range events {
		fn(ev)
	}
	<-ctx.Done()
	f.mu.Lock()
	f.WatchEnded = true
	f.mu.Unlock()
	return nil
}

func (f *Fake) Ports(_ context.Context, name string) ([]backend.Port, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return nil, backend.ErrNotFound
	}
	f.Calls = append(f.Calls, "ports "+name)
	if err := f.PortsErr[name]; err != nil {
		return nil, err
	}
	return append([]backend.Port{}, f.Listeners[name]...), nil
}

// SetListeners replaces the listeners of an environment for the next poll.
func (f *Fake) SetListeners(name string, ports []backend.Port) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Listeners[name] = ports
}

// New returns a Fake with dev1 running, dev2 stopped and one checkpoint on dev1.
func New() *Fake {
	return &Fake{
		Envs: map[string]backend.Env{
			"dev1": {Name: "dev1", VMID: 9100, Status: "running", IP: "10.0.0.5", Created: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)},
			"dev2": {Name: "dev2", VMID: 9101, Status: "stopped"},
		},
		Cps:         map[string][]backend.Checkpoint{"dev1": {{ID: "cp-1", Time: time.Unix(1700000000, 0), Comment: "first"}}},
		Pushed:      map[string]string{},
		Established: map[string]bool{},
		Gets:        map[string]int{},
		Svcs:        map[string][]backend.Service{},
		Listeners:   map[string][]backend.Port{},
		Logs: []backend.LogLine{
			{Time: time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC), Stream: "stdout", Data: "started\n"},
			{Time: time.Date(2026, 11, 19, 8, 0, 1, 0, time.UTC), Stream: "stderr", Data: "warning\n"},
		},
	}
}

// --- services (SPEC 19.1) ---

func (f *Fake) Services(_ context.Context, name string) ([]backend.Service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return nil, backend.ErrNotFound
	}
	return append([]backend.Service{}, f.Svcs[name]...), nil
}

func (f *Fake) PutService(_ context.Context, name string, spec backend.ServiceSpec, wait time.Duration) (backend.Service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.Envs[name]
	if !ok {
		return backend.Service{}, backend.ErrNotFound
	}
	if err := backend.ValidateServiceSpec(spec); err != nil {
		return backend.Service{}, err
	}
	if spec.Args == nil {
		spec.Args = []string{}
	}
	if spec.Needs == nil {
		spec.Needs = []string{}
	}
	svcs := f.Svcs[name]
	for _, s := range svcs {
		if s.HTTPPort != 0 && spec.HTTPPort != 0 && s.Name != spec.Name {
			return backend.Service{}, backend.ConflictError("another service already has an HTTP port configured")
		}
	}
	svc := backend.Service{ServiceSpec: spec, State: backend.ServiceState{Status: "running", PID: 100 + len(svcs), StartedAt: time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)}}
	replaced := false
	for i, s := range svcs {
		if s.Name == spec.Name {
			svc.State.PID = s.State.PID
			svcs[i] = svc
			replaced = true
		}
	}
	if !replaced {
		svcs = append(svcs, svc)
	}
	f.Svcs[name] = svcs
	if spec.HTTPPort != 0 {
		p := spec.HTTPPort
		e.HTTPPort = &p
		f.Envs[name] = e
	}
	f.Calls = append(f.Calls, fmt.Sprintf("putservice %s %s wait=%s", name, spec.Name, wait))
	return svc, nil
}

func (f *Fake) DeleteService(_ context.Context, name, svc string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return backend.ErrNotFound
	}
	svcs := f.Svcs[name]
	for i, s := range svcs {
		if s.Name == svc {
			f.Svcs[name] = append(svcs[:i:i], svcs[i+1:]...)
			f.Calls = append(f.Calls, "delservice "+name+" "+svc)
			return nil
		}
	}
	return backend.NotFoundError("service " + svc + " not found")
}

func (f *Fake) ControlService(_ context.Context, name, svc string, a backend.ServiceAction) (backend.Service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return backend.Service{}, backend.ErrNotFound
	}
	if err := backend.ValidateServiceAction(a); err != nil {
		return backend.Service{}, err
	}
	for i, s := range f.Svcs[name] {
		if s.Name == svc {
			switch a.Op {
			case "stop":
				s.State = backend.ServiceState{Status: "stopped", ExitCode: 0}
			case "start", "restart":
				s.State = backend.ServiceState{Status: "running", PID: 100 + i, StartedAt: time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)}
			}
			f.Svcs[name][i] = s
			f.Calls = append(f.Calls, "service "+a.Op+" "+name+" "+svc+" "+a.Signal)
			return s, nil
		}
	}
	return backend.Service{}, backend.NotFoundError("service " + svc + " not found")
}

func (f *Fake) ServiceLogs(ctx context.Context, name, svc string, opts backend.LogOptions, fn func(backend.LogLine)) error {
	f.mu.Lock()
	if _, ok := f.Envs[name]; !ok {
		f.mu.Unlock()
		return backend.ErrNotFound
	}
	found := false
	for _, s := range f.Svcs[name] {
		if s.Name == svc {
			found = true
		}
	}
	lines := f.Logs
	f.Calls = append(f.Calls, fmt.Sprintf("logs %s %s lines=%d follow=%s sincenow=%v", name, svc, opts.Lines, opts.Follow, opts.SinceNow))
	f.mu.Unlock()
	if !found {
		return backend.NotFoundError("service " + svc + " not found")
	}
	if !opts.SinceNow {
		if opts.Lines > 0 && opts.Lines < len(lines) {
			lines = lines[len(lines)-opts.Lines:]
		}
		for _, l := range lines {
			fn(l)
		}
	}
	if opts.Follow > 0 {
		select {
		case <-time.After(opts.Follow):
		case <-ctx.Done():
		}
	}
	return nil
}

// Update merges non-empty settings into the environment, as the LXC backend does.
func (f *Fake) Update(_ context.Context, name string, s backend.Settings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.Envs[name]
	if !ok {
		return backend.ErrNotFound
	}
	if err := backend.ValidateURLAuth(s.URLAuth); err != nil {
		return err
	}
	if s.URLAuth != "" {
		e.URLAuth = s.URLAuth
	}
	if s.IdleTimeout != nil {
		d := *s.IdleTimeout
		e.IdleTimeout = &d
	}
	f.Envs[name] = e
	f.Calls = append(f.Calls, "update "+name)
	return nil
}

func (f *Fake) Create(_ context.Context, name string, o backend.CreateOptions) (backend.Env, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Created = o
	if err := backend.ValidateName(name); err != nil {
		return backend.Env{}, err
	}
	if _, ok := f.Envs[name]; ok {
		return backend.Env{}, backend.ErrExists
	}
	e := backend.Env{Name: name, VMID: 9102, Status: "running", IP: "10.0.0.7", Created: time.Now()}
	e.IdleTimeout = o.IdleTimeout
	f.Envs[name] = e
	f.Calls = append(f.Calls, "create "+name)
	return e, nil
}

func (f *Fake) List(context.Context) ([]backend.Env, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []backend.Env{}
	for _, n := range []string{"dev1", "dev2", "dev3"} {
		if e, ok := f.Envs[n]; ok {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *Fake) Get(_ context.Context, name string) (backend.Env, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Gets[name]++
	e, ok := f.Envs[name]
	if !ok {
		return backend.Env{}, backend.ErrNotFound
	}
	return e, nil
}

// Start marks the environment running. An environment without an IP gets
// 10.0.0.6, as DHCP would give one.
func (f *Fake) Start(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.Envs[name]
	if !ok {
		return backend.ErrNotFound
	}
	if err := f.StartErr[name]; err != nil {
		f.Calls = append(f.Calls, "start "+name)
		return err
	}
	e.Status = "running"
	if e.IP == "" {
		e.IP = "10.0.0.6"
	}
	f.Envs[name] = e
	f.Calls = append(f.Calls, "start "+name)
	return nil
}

// Stop marks the environment stopped. The IP is kept so a test can set one
// before a wake.
func (f *Fake) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.Envs[name]
	if !ok {
		return backend.ErrNotFound
	}
	e.Status = "stopped"
	f.Envs[name] = e
	f.Calls = append(f.Calls, "stop "+name)
	return nil
}

func (f *Fake) Destroy(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return backend.ErrNotFound
	}
	delete(f.Envs, name)
	f.Calls = append(f.Calls, "destroy "+name)
	return nil
}

func (f *Fake) Exec(ctx context.Context, name string, cmd []string, o backend.ExecOptions) (int, error) {
	f.mu.Lock()
	if _, ok := f.Envs[name]; !ok {
		f.mu.Unlock()
		return -1, backend.ErrNotFound
	}
	f.Calls = append(f.Calls, strings.Join(cmd, " "))
	f.Root = append(f.Root, o.Root)
	established := f.Established[name]
	f.mu.Unlock() // the rest may block on ctx or stdin; never hold the lock there
	if cmd[0] == "exit" {
		return 7, nil
	}
	if cmd[0] == "sleep" { // runs until the context ends, like a long-lived process
		<-ctx.Done()
		return 130, nil
	}
	if cmd[0] == "ss" { // the idle loop's connection check
		if established {
			io.WriteString(o.Stdout, "ESTAB 0 0 10.0.0.5:22 10.0.0.9:51234\n")
		}
		return 0, nil
	}
	var in []byte
	if o.Stdin != nil {
		in, _ = io.ReadAll(o.Stdin)
	}
	// The daemon's fs/write runs `sh -c 'f="$1"; ...' sh <path> <mode>`. Keep the
	// contents so a test can check what a push wrote, and answer with the size.
	if cmd[0] == "sh" && len(cmd) >= 5 && strings.Contains(cmd[2], `cat > "$f"`) {
		f.mu.Lock()
		f.Pushed[cmd[4]] = string(in)
		f.mu.Unlock()
		fmt.Fprintf(o.Stdout, "%d\n", len(in))
		return 0, nil
	}
	// fs/read is `cat -- <path>`. Serve pushed contents, else fail like cat.
	if cmd[0] == "cat" && len(cmd) == 3 {
		f.mu.Lock()
		c, ok := f.Pushed[cmd[2]]
		f.mu.Unlock()
		if !ok {
			fmt.Fprintf(o.Stderr, "cat: %s: No such file or directory\n", cmd[2])
			return 1, nil
		}
		io.WriteString(o.Stdout, c)
		return 0, nil
	}
	if len(in) > 0 {
		io.WriteString(o.Stdout, "stdin:"+string(in)+"\n")
	}
	io.WriteString(o.Stdout, "cmd:"+strings.Join(cmd, " ")+"\n")
	if len(o.Env) > 0 {
		io.WriteString(o.Stdout, "env:"+strings.Join(o.Env, ",")+"\n")
	}
	if o.Dir != "" {
		io.WriteString(o.Stdout, "dir:"+o.Dir+"\n")
	}
	if o.Stderr != nil {
		io.WriteString(o.Stderr, "err\n")
	}
	return 0, nil
}

func (f *Fake) Push(_ context.Context, name, local, remote string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "push "+name+" "+local+" "+remote)
	return nil
}

func (f *Fake) Pull(_ context.Context, name, remote, local string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "pull "+name+" "+remote+" "+local)
	return nil
}

func (f *Fake) Checkpoint(_ context.Context, name, comment string) (backend.Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return backend.Checkpoint{}, backend.ErrNotFound
	}
	cp := backend.Checkpoint{ID: fmt.Sprintf("cp-%d", len(f.Cps[name])+1), Time: time.Now(), Comment: comment}
	f.Cps[name] = append(f.Cps[name], cp)
	f.Calls = append(f.Calls, "checkpoint "+name)
	return cp, nil
}

// ListCheckpoints returns oldest first, as the LXC backend does.
func (f *Fake) ListCheckpoints(_ context.Context, name string) ([]backend.Checkpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return nil, backend.ErrNotFound
	}
	return f.Cps[name], nil
}

func (f *Fake) DeleteCheckpoint(_ context.Context, name, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cps := f.Cps[name]
	for i, cp := range cps {
		if cp.ID == id {
			f.Cps[name] = append(cps[:i:i], cps[i+1:]...)
			f.Calls = append(f.Calls, "delcp "+name+" "+id)
			return nil
		}
	}
	return fmt.Errorf("checkpoint %s: %w", id, backend.ErrNotFound)
}

func (f *Fake) Restore(_ context.Context, name, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Envs[name]; !ok {
		return backend.ErrNotFound
	}
	f.Calls = append(f.Calls, "restore "+name+" "+id)
	return nil
}
