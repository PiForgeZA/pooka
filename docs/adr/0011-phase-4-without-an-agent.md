# 0011: Phase 4 runs without an agent inside the environment

Status: accepted
Date: 2026-11-11, accepted 2026-11-19

## Context

SPEC section 17 planned phase 4 as "an agent inside the environment for streaming
exec, PTY, file watch and services". Sprites runs its agent inside the microVM because
Firecracker is a hard boundary. The host cannot see inside the VM without it.

LXC is not a hard boundary. The host kernel runs the container. The host sees the
container's namespaces, cgroup and filesystem. pookad already runs commands inside the
environment through `lxc-attach` in under 10 ms (ADR 0006).

Spikes on the real host on 2026-11-11, container 9103, LXC 6.0.0, kernel 6.8:

| Need | Host-side method | Result |
|---|---|---|
| listening ports | read `/proc/<init pid>/net/tcp` and `tcp6` | 11 ms, no exec |
| port to PID | scan `fd` of the processes in cgroup `/sys/fs/cgroup/lxc/<vmid>/`, map with `NSpid` | works; host PID 3237070 is container PID 535 |
| file events | inotify on `/proc/<init pid>/root/home/pooka` | create, modify and delete events arrive |
| service supervisor | systemd inside the template | systemd 255, `is-system-running` is `running` |

The phase 1 goals say: no agent inside the environment. Every phase so far kept that
goal.

## Decision

Phase 4 ships no agent. pookad does the work with standard tools that already exist
inside the environment, or on the host.

- **Services** are systemd units inside the environment. pookad writes the definition
  to `/etc/pooka/services/<svc>.json` and a unit to
  `/etc/systemd/system/pooka-<svc>.service`, then runs `systemctl` through
  `Backend.Exec` as root. Logs go to journald. `journalctl -o json` serves the logs
  endpoint. The definitions live in the environment's filesystem. They travel with
  checkpoints and survive a daemon restart. pookad keeps no copy.
- **Ports watch** runs `ss -Hltnp` inside the environment once per second while a
  watcher is connected. pookad diffs the snapshots. The idle check already uses `ss`
  the same way (ADR 0009).
- **File watch** runs `inotifywait -m` inside the environment through `Backend.Exec`
  as root. The template gains the `inotify-tools` package.
- **Detached exec sessions** live in pookad memory. A session with
  `max_run_after_disconnect` greater than zero keeps its process, its PTY and a
  bounded output buffer after the client leaves. A client attaches by session id.
  The default stays zero: the process ends when the client disconnects (ADR 0006).
- **TCP proxy** dials the environment's IP from the host. The `host` field must name
  the environment itself.

The "tools inside the environment" implementations (services, ports, file watch) live
in one package, `internal/guest`, that takes an exec function instead of an LXC
handle. The LXC backend passes its own `Exec`. A later VM backend passes a guest exec
and gets the same three features without new code. This is the hedge against a
phase 5 agent: only the exec primitive is backend-specific.

Every function sits behind the `Backend` interface. The HTTP backend maps each one to
a daemon endpoint. A VM backend in phase 5 implements the same methods through a
guest agent or guest exec. Commands never learn which way it happened.

## Alternatives

- **A Go agent in the template**, started by systemd, reached over a Unix socket on a
  bind mount or over the environment's IP. Rejected for LXC: a second binary to
  version and release, a template rebuild for every agent change, a protocol to
  design, and no capability that the host does not already have.
- **Host-side `/proc` reads instead of `ss` inside.** Measured and faster. Kept in
  reserve for ports if one exec per second per watcher costs too much. Not chosen
  first because the inside path also works over SSH, gives container PIDs directly,
  and matches the idle check.
- **Host-side inotify through `/proc/<pid>/root`.** Measured and works. Rejected:
  an absolute symlink under that path resolves against the host root, so a watch
  request could name host files. A safe version needs `openat2` with
  `RESOLVE_IN_ROOT` and a watch on `/proc/self/fd/<n>`. `inotifywait` inside the
  environment has no such problem and needs no new Go dependency.

## Consequences

- The template needs a rebuild for `inotify-tools`. Environments made from the old
  template get an error from file watch that names the package. Services, ports,
  sessions and the TCP proxy work on old environments.
- `/etc/pooka/services` inside the environment is state. A user can read it, change
  it with `pct exec` and carry it in a checkpoint. Proxmox stays the source of truth
  for the environment itself. The daemon and client stay stateless.
- A daemon restart ends detached sessions. The `setpriv --pdeathsig KILL` chain from
  ADR 0006 ends their processes.
- The SSH transport gets services, ports and file watch. It gets no detached
  sessions and no TCP proxy; those need the daemon. The CLI says so.
- Services start at boot in dependency order. That gives the Sprites cold-wake
  behaviour with no code: idle stop ends the environment, a URL request starts it,
  systemd starts the services.
- Deviations from Sprites: logs come from journald, not from a file under
  `/.sprite/logs`; the proxy does not start a stopped service, it answers 502 and
  names it; delete refuses while another service needs the service.
