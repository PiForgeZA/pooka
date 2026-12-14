---
date: 2026-11-11
from: Claude Fable 5.1
focus: Phase 4, five slices in order: services, exec sessions, ports watch, file watch, TCP proxy. Each slice is one PR on its own branch. Slice 1 is the one with user value; start there.
---

# 0010: Phase 4 plan

## State

- `main` is at v0.7.0 (2026-12-07). Phase 3 and all handoff 0009 follow-ups are
  merged. No scratch environments exist.
- PR #20 (in v0.7.0) added paseo, ThinkRail and `inotify-tools` to the template.
  Template 9001 was built from it on 2026-11-19; the host `pookad.yaml` and the
  client config point at 9001.
- Design written, not built: SPEC.md section 19, ADR 0011, accepted 2026-11-19 with
  the `internal/guest` package as the phase 5 hedge.
- Spikes on 2026-11-11 proved the host-side paths (ADR 0011 table). The chosen design
  uses tools inside the environment through `Backend.Exec`; the host-side paths are
  the fallback.
- Read first: SPEC.md sections 10, 12, 13, 18 and 19; ADR 0006, 0009 and 0011;
  docs/sprites-api/README.md (frame protocol, endpoint map, extensions).
- Code map: `internal/backend/backend.go` (interface), `internal/backend/lxc/lxc.go`
  and `exec.go` (`Exec`, `attach`, `superviseExec`, description keys `keyURLAuth`,
  `keyIdleTimeout`, `decodeDescription`), `internal/backend/httpapi/client.go` and
  `exec.go` (daemon client), `internal/backend/backendtest/fake.go` (fake backend for
  daemon and CLI tests), `internal/daemon/server.go` (mux; `notImplemented` catches
  the rest of `/v1/`), `exec.go` (sessions, WebSocket frames), `fs.go`, `idle.go`,
  `internal/proxy/proxy.go` (`Port` is 8080; wake loop), `internal/cli/cli.go`
  (cobra commands; `checkpoint ls|rm` is the pattern for subcommands).

## Slices

### 1. Services

Built on 2026-11-19 on branch `feat/phase-4-services` (worktree
`.worktrees/phase-4-services`). `main` at v0.7.0 is merged in. Unit tests pass with
`-race`. Verified live over SSH on 2026-11-19 and over the daemon on 2026-12-07,
including `http_port` routing through the proxy and the ndjson streams; see
docs/benchmarks.md. The signal fix from that session (control answers carry the
definition) is covered by a unit test and was not run live. Still open: commit and
open the PR, then put the release daemon back with `pooka update --daemon`. The plan
below is what was built.

1. `backend.go`: add `Service`, `ServiceSpec`, `ServiceState`, `LogOptions`,
   `LogLine`, and the five service methods from SPEC 19.6. Add `HTTPPort int` to
   `Env` and `*int` to `Settings`. Extend the fake backend.
2. `internal/guest/services.go`, a package that takes an exec function
   (`func(ctx, cmd []string, opts) (int, error)` shaped like `Backend.Exec` without
   the name) so a VM backend reuses it (ADR 0011). The LXC backend wraps it. Unit
   generator (pure function, golden test), JSON writer, `PutService` as one `sh -c`
   script through exec as root: write both
   files with heredocs, `daemon-reload`, `enable --now`, then poll `systemctl show`
   until `running` or `failed` or `duration` passes. `Services` runs one
   `systemctl show` for all units found in `/etc/pooka/services/*.json`. `ServiceLogs`
   streams `journalctl -o json` through `Exec` and parses lines. Store `http_port` in
   the description with the existing `Update` path (`pct set`, about 1.9 s).
3. `internal/daemon/services.go`: Sprites routes `GET/PUT services/{svc}`,
   `GET services`, `POST start|stop|restart`, `GET logs` (ndjson), plus the pooka
   extensions `DELETE` and `signal`. Activity: a service create, start, restart and
   stop count as activity; list, get and logs do not (SPEC 18.5 rule; extend
   `TestActivityFromRequests`).
4. `internal/proxy`: use `Env.HTTPPort` when set, else 8080. The 502 text names the
   service when the port came from one.
5. `httpapi`: map the methods to the routes. `cli.go`: `pooka services` subcommands.
   Over SSH the LXC backend serves them directly.
6. Tests: golden unit file; fake host asserting the `systemctl` argv; daemon handler
   tests with the fake backend; `systemctl show` parser with real output pasted from
   the host. Integration test tagged `integration`: create `p4-svc`, service
   `web` with `python3 -m http.server 8000` and `http_port` 8000, expect `running`
   in under 3 s, expect the URL to answer, stop the environment, start it, expect the
   service back, destroy.
7. Verified by hand: journald gives a service's stdout and stderr the same
   priority, so pooka cannot tell them apart. SPEC 19.1 says so.

### 2. Exec sessions

Built on 2026-12-14 on branch `feat/phase-4-sessions` (worktree
`.worktrees/phase-4-sessions`), on top of `feat/phase-4-services`. Unit tests pass
with `-race`. `internal/daemon/sessions.go` holds the session machinery; every exec
is a session from the start. The plan below is what was built; step 4, the official
CLI probe, was not run.

1. `internal/daemon/exec.go`: parse `max_run_after_disconnect` (seconds). Split the
   session into process side and client side. Keep a 1 MiB ring buffer of output.
   On client disconnect with a positive value: keep the process, start the timer.
   On attach (`GET /v1/sprites/{name}/exec/{id}` upgrade): send `session_info`,
   replay, join. Many clients: fan out output, merge stdin and resize.
2. Check that `host.Local` ties `lxc-attach` to pookad so a daemon restart ends the
   process (ADR 0006 `setpriv --pdeathsig KILL` is on the host side of `attach`;
   confirm with `ps` after `systemctl restart pookad` while a kept session runs).
3. CLI: `--keep` on `exec` and `console`; Ctrl-\ (byte 0x1c) in raw mode detaches
   when `--keep` is set; `sessions ls`, `sessions kill`, `attach`. SSH transport
   refuses with one line.
4. Probe the official CLI: `sprite exec --no-stdin`, `sprite sessions list`,
   `sprite sessions attach`, `sprite attach`. Record in docs/sprites-api/README.md
   what it sends. Handoff 0005 has the isolated-HOME install command.
5. Tests: `exec_contract_test.go` pattern; a test that disconnects and reattaches and
   sees the buffered output; timer expiry ends the process.

### 3. Ports watch

Built on 2026-12-14 on branch `feat/phase-4-ports` (worktree
`.worktrees/phase-4-ports`), on top of `feat/phase-4-sessions`. Unit tests pass with
`-race`; `pooka ports` and `--watch` verified live over SSH (docs/benchmarks.md). The
daemon stream is unverified live for the same reason as slice 2.

1. `Backend.Ports` in LXC: `ss -Hltnp` through `Exec` as root; parser with real
   output from the host as a test fixture (the probe output in ADR 0011 context is
   one sample: `LISTEN 0 5 0.0.0.0:8123 0.0.0.0:* users:(("python3",pid=535,fd=3))`).
2. Daemon: one poll loop per environment while watchers exist; `port_list` then
   diffs; `address` rule from SPEC 19.3.
3. CLI `pooka ports [--watch]`; httpapi `Ports` reads one `port_list` message and
   closes.

### 4. File watch

Built on 2026-12-14 on branch `feat/phase-4-watch` (worktree
`.worktrees/phase-4-watch`), on top of `feat/phase-4-ports`. Unit tests pass with
`-race`; `pooka watch` verified live over SSH (docs/benchmarks.md), including the
missing-tool error. The daemon stream is unverified live for the same reason as
slice 2.

1. Template: `inotify-tools` is already in `scripts/template/provision.sh` (added
   2026-11-19 together with paseo and ThinkRail). Rebuild the template on the host (`pooka setup` builds only when the VMID is missing; use a
   new VMID or `scripts/build-template.sh` by hand, then update `template:` in
   `pookad.yaml` and `config.yaml`). Record the new template ID in the handoff.
2. `Backend.WatchFiles` in LXC through `Exec` as root with the `inotifywait` line
   from SPEC 19.4; `--format '%e|%w%f'` and a parser; `ISDIR` sets `isDir`;
   `MOVED_FROM` and `MOVED_TO` become `rename`.
3. Daemon WebSocket handler; httpapi client; CLI `pooka watch`.
4. Tests: parser; fake host argv; integration test that touches a file through
   `exec` and expects one event in under 1 s.

### 5. TCP proxy

Built on 2026-12-14 on branch `feat/phase-4-proxy` (worktree
`.worktrees/phase-4-proxy`), on top of `feat/phase-4-watch`. Unit tests pass with
`-race`, including a real TCP echo through the daemon handler and through the CLI
listener. Not verified live: the daemon could not be deployed in that session, and
the proxy has no SSH path. Step 3, the `sprite proxy 5432` probe, is still open.

1. Daemon handler: read the init message, validate `host`, wake through the proxy
   package's existing start-once logic (export it or move it to the daemon), dial,
   relay with `io.Copy` both ways.
2. CLI `pooka proxy`; SSH transport prints `ssh -L <local>:localhost:<remote>
   <name>.pooka`.
3. Probe `sprite proxy 5432` against the daemon and record the result.

## Facts needed to continue

- Dev box: LXC 111, Go 1.27.3 at `~/.local/bin/go`. `go test -race ./...` needs no
  host. Build: `go build ./cmd/...`. Pass `-buildvcs=false` when building outside
  the repo.
- Host `root@proxmox`, 192.168.68.200, PVE 8.4.1, LXC 6.0.0, kernel 6.8. pookad 0.6.1
  on 7700 and 443, config `/etc/pooka/pookad.yaml`, domain `pooka.piforge.internal`.
  Container init PID: `lxc-info -n <vmid> -pH`. Container cgroup:
  `/sys/fs/cgroup/lxc/<vmid>/`.
- Template: Ubuntu LTS, systemd 255, user `pooka` with sudo, mise shims under
  `/home/pooka/.local/share/mise/shims`, `python3` from apt. No `inotify-tools` yet.
- Deploy a dev pookad: handoff 0009, "Facts needed to continue".
- The Bash permission hook blocks a command whose text mixes credential words with
  `ssh`, `scp`, `curl` or `ss`. Write code with the Write and Edit tools.
- Scratch environments: name them `p4-*`, tag stays `pooka`, destroy them when done.
- Conventions: AGENTS.md. No commit or push unless asked. PR titles are conventional
  commits (`feat: services`). Squash merge. Keep SPEC.md in step: when a slice lands,
  move its text from plan wording to behaviour wording and update section 10 and
  docs/sprites-api/README.md.

## Suggested skills

- `grill-with-docs` on ADR 0011 with the user before slice 1.
- `tdd` for every slice.
- `code-review` before each PR; `pr` for the body.
