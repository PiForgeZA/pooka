# pooka specification, phase 1

This document uses simplified technical English. Sentences are short. Each sentence gives
one fact or one instruction.

## 1. Purpose

pooka creates isolated Linux environments on a Proxmox VE host. A user creates an
environment with one command. The environment is ready in seconds. The environment keeps
its files until the user destroys it.

Phase 1 serves one user on one host. Later phases serve more users and more hosts.

## 2. Terms

- **host**: the Proxmox VE node that runs environments.
- **environment**: one LXC container that pooka manages. The Sprites product calls this a
  sprite. pooka uses "environment" in docs and the environment name in commands.
- **template**: an LXC container converted to a Proxmox template. Every environment is a
  linked clone of a template.
- **checkpoint**: a Proxmox snapshot of an environment's filesystem.
- **backend**: the code that talks to one hypervisor type. Phase 1 has one backend: LXC.
- **domain**: the DNS suffix under which environment URLs live. Set in `pookad.yaml`.
- **URL**: `https://<name>-<org>.<domain>`. The proxy routes it to port 8080 in the
  environment.
- **proxy**: the part of `pookad` that serves URLs, wakes environments and ends TLS.
- **idle**: an environment with no activity for its idle timeout and no established
  TCP connection inside. Section 18 defines activity.

## 3. Goals

- Create a ready environment in less than 5 seconds after the command starts.
- Start a stopped environment in less than 2 seconds.
- Make a checkpoint in less than 3 seconds.
- Run with no daemon, no database and no agent inside the environment.
- Keep all state in Proxmox. A user can inspect or repair everything with `pct`.

## 4. Non-goals for phase 1

- Hardware isolation. LXC shares the host kernel.
- HTTPS URLs for environments. Phase 3 adds them, section 18.
- Automatic sleep on idle. Phase 3 adds it, section 18.
- Multiple hosts or multiple users.
- The Sprites HTTP API.

## 5. Host requirements

- Proxmox VE 8.x or 9.x.
- One storage of type `lvmthin` or `zfspool` with content type `rootdir`. Linked clones
  and snapshots need this. Directory storage is not supported.
- SSH access for the user as `root`, or as a user with `pct` rights through sudo.
- One template container. Section 7 describes it.

## 6. Client requirements

- Linux or macOS.
- An SSH key that the host accepts.
- The `pooka` binary.

## 7. The template

The template gives environments their speed. Build it once. Rebuild it when tools change.

1. Create an unprivileged Ubuntu LTS container on the thin storage.
2. Set `features: nesting=1,keyctl=1` so systemd and Docker work.
3. Install base packages with apt, including `inotify-tools` for file watch, section
   19.4. Install mise. Install language runtimes, coding agents, herdr and paseo with
   mise from `/etc/mise/config.toml`. The repo keeps this file at
   `scripts/template/mise.toml`. Edit it to change the tool set. Install ThinkRail
   with its own installer in `scripts/template/agents.sh`.
4. Create a user named `pooka` with passwordless sudo. mise installs tools for this user.
   Commands run as `pooka`, not root.
5. Install the agent toolchain for the `pooka` user: rtk with its Claude Code hook and
   Codex instructions, the `mattpocock/skills` and `ponytail` plugins for Claude Code
   and for Codex, and the `claude-code-security-hooks` scripts with their settings.
   Plugins update themselves when the agent starts. Codex does not trust a plugin's
   hooks until the user accepts them once in `/hooks`; the skills work without that.
6. Place `/etc/pooka/firstboot.sh`. The create command runs this script once. See section 9.
7. Clean caches and logs. Stop the container.
8. Convert it with `pct template <id>`.
9. Record the template ID in the pooka config file.

pooka ships a script, `scripts/build-template.sh`, that does steps 1 to 8. The script
is embedded in the `pooka` binary; `pooka setup` copies it to the host and runs it.

## 8. Configuration

pooka reads `~/.config/pooka/config.yaml`. Example:

```yaml
host: root@proxmox
template: 9000
storage: local-lvm
bridge: vmbr0
vmid_range: [9100, 9199]
disk_gb: 32
cores: 4
memory_mb: 8192
ssh_pubkey: ~/.ssh/id_ed25519.pub
daemon_url: https://api.192-168-68-200.sslip.io   # optional; selects the daemon transport
token_file: ~/.config/pooka/token # or token: <value>
ca_file: ~/.config/pooka/ca.pem   # the daemon's CA for an https daemon_url; this is the default
```

Transport selection (ADR 0005): if `daemon_url` is set, commands go to `pookad` over
HTTP. Otherwise they go over SSH. `--transport ssh|daemon` on any command forces one.
The environment variables `SPRITES_API_URL` and `SPRITE_TOKEN` override `daemon_url`
and `token`, so one shell serves both `pooka` and the official `sprite` CLI.

The template runs an SSH server that accepts keys only and refuses root. `create` passes
the contents of the file named by `ssh_pubkey` to the firstboot script as
`POOKA_SSH_PUBKEY`. The file holds one or more public keys, one per line. The firstboot
script appends them all to `authorized_keys`. The user can then reach the environment
with `ssh pooka@<ip>` and with tools such as herdr. SSH keys are pooka's job. Dotfiles
carry configuration, not keys. ADR 0012.

A `.pooka` file in the current directory can name the active environment. The command
`pooka use <name>` writes it. Commands without a name use the active environment.

`pooka setup` writes the config file (ADR 0007). It connects to the host over SSH,
reads the thin storages, bridges, address and architecture, asks each question with a
default, builds the template if the VMID does not exist, installs `pookad`, saves the
token to `~/.config/pooka/token`, and verifies with a list. Every answer is a flag.
`--yes` takes the flags and defaults without asking. `--daemon=false` keeps SSH as the
transport. `--pookad <file>` pushes a local daemon binary instead of the release.

A host that already runs `pookad` is the source of the defaults: template, disk,
cores, memory and domain from `/etc/pooka/pookad.yaml`, storage and bridge from the
template's config. Flags the user sets still win. When the host runs the same
version as the client, setup keeps the daemon: no binary push, no restart. So a
second machine joins with `pooka setup --yes`. Setup installs again when the host
has no `pookad`, runs another version, gets `--pookad`, or gets `--reinstall`.

## 9. Create

`pooka create <name>` does these steps:

1. Validate the name. Allow lowercase letters, digits and hyphens. Maximum 32 characters.
2. Refuse if an environment with that name exists.
3. Pick the lowest free VMID in `vmid_range`.
4. Run `pct clone <template> <vmid> --hostname <name>`. Do not pass `--full`. This makes a
   linked clone.
5. Set cores, memory and the `pooka` tag. Set the description to a JSON object with the
   pooka version, the creation time and the template ID.
6. Resize the root disk to `disk_gb` if the template is smaller. A resize costs about
   23 s, so build the template at `disk_gb` (default 32 GB, thin) and this step is a no-op.
7. Run `pct start <vmid>`.
8. Wait until `pct exec <vmid> -- systemctl is-system-running` returns `running` or
   `degraded`. Time out after 30 seconds.
9. Run `pct exec <vmid> -- /etc/pooka/firstboot.sh` if the file exists. Pass the
   environment name in `POOKA_NAME` and the public key in `POOKA_SSH_PUBKEY`.
10. Print the name, VMID and IP address.

The firstboot script can set git identity, copy dotfiles and read secrets. pooka does
not manage secrets in phase 1. The user puts them in the firstboot script or copies them
with `pooka push`.

## 10. Commands

Each command maps to `pct` calls on the host over SSH. The table gives the mapping.

| Command | Host action |
|---|---|
| `pooka create <name>` | Section 9. |
| `pooka ls` | `pct list`, filtered by the `pooka` tag. Show name, VMID, status, IP. Over the daemon, also the URL. |
| `pooka exec <name> -- <cmd...>` | `lxc-attach` runs an exec supervisor and `runuser -l pooka --session-command '<cmd...>'`. Add `-t` for a TTY. `--root` runs as root. The supervisor ends the process session when the client disconnects. See ADR 0006. |
| `pooka console <name>` | `exec` of `bash -l` with a TTY. |
| `pooka push <name> <local> <remote>` | `scp` to host, then `pct push`. |
| `pooka pull <name> <remote> <local>` | `pct pull`, then `scp` from host. |
| `pooka checkpoint <name> [--comment c]` | `pct snapshot <vmid> cp-<unix-time> --description c`. |
| `pooka checkpoint ls <name>` | `pct listsnapshot <vmid>`. |
| `pooka checkpoint rm <name> <id>` | `pct delsnapshot <vmid> <id>`. |
| `pooka restore <name> <id>` | `pct stop`, `pct rollback <vmid> <id>`, then on `lvmthin` storage `tune2fs -f -E clear_mmp $(pvesm path <rootfs volid>)`, then `pct start`. See ADR 0003. |
| `pooka stop <name>` | `pct shutdown <vmid>`, then `pct stop` after 10 seconds. |
| `pooka start <name>` | `pct start <vmid>`. |
| `pooka destroy <name>` | `pct stop`, then `pct destroy <vmid> --purge`. |
| `pooka use <name>` | Write `.pooka` in the current directory. |
| `pooka setup` | Section 8. Copies the embedded `scripts/` to `/root/pooka-scripts`, runs `build-template.sh` and `install-daemon.sh` there as needed. |
| `pooka update [--cli\|--daemon] [--version vX.Y.Z] [--pookad <file>]` | Without flags, both the CLI and, when `host` is set, the daemon. CLI: download the release archive for this OS and architecture, verify it against `checksums.txt`, rename the binary over the running one. Refuse when the binary's directory is not writable and name it. Daemon: the `setup` steps on the host: copy the scripts, fetch or push `pookad`, run `install-daemon.sh`, which keeps `pookad.yaml`. Fail if the installed daemon version cannot be read. For a downloaded release, fail if it differs from the requested version. Print the version before and after on success. `upgrade` is an alias. |
| `pooka version` | Print the CLI version and the daemon version from `GET /healthz`, or from `pookad --version` over SSH when no `daemon_url` is set. |
| `pooka url <name> [--auth sprite\|public] [--open]` | Section 18.4. `--auth` writes `url_auth` into the description with `pct set`. Daemon transport only; SSH has no URL. |
| `pooka idle <name> [<duration>\|off]` | Section 18.5. Writes `idle_timeout` into the description with `pct set`. Without a value, shows it. |
| `pooka ip <name>` | Print the IP address from `Get`. Fails with a hint when the environment is stopped. |
| `pooka ssh-proxy <name>[.pooka]` | For `ssh ProxyCommand`. `Get`, then `Start` if stopped, then poll port 22 for up to 30 s, then forward stdin and stdout to it. |
| `pooka services ...` | Section 19.1. |
| `pooka exec --keep <d>`, `pooka console --keep <d>`, `pooka sessions ls\|kill`, `pooka attach <name> <id>` | Section 19.2. Daemon transport only. |
| `pooka ports <name> [--watch]` | Section 19.3. |
| `pooka watch <name> <path>...` | Section 19.4. |
| `pooka proxy <name> <local>[:<remote>]...` | Section 19.5. Daemon transport only. |
| `pooka ssh-config [--install]` | Print the `Host *.pooka` entry for `~/.ssh/config`: user `pooka`, the ProxyCommand above, `StrictHostKeyChecking accept-new`, a known_hosts file next to the config. `--install` appends it once. `pooka setup` offers the same. `destroy` removes the environment's known_hosts entry. |

Rules:

- Commands act only on containers with the `pooka` tag. Refuse all others.
- `restore` and `destroy` ask the user to type the name. The `--force` flag skips this.
- `exec` returns the exit code of the command inside the environment.
- All commands accept `-n <name>` as an alternative to the positional name.
- Over the daemon, `exec --root` uses the pooka extension route
  `/pooka/v1/sprites/{name}/exec?root=true`. The Sprites API has no run-as-root
  option.
- With a TTY, `exec` keeps the session that `lxc-attach` gave its terminal to
  (`runuser --session-command`), so the shell has job control and Ctrl-C works.
- Exec over SSH uses a dedicated connection. Other SSH calls use connection multiplexing.
- On Linux, killing the client also closes its dedicated SSH connection. On other
  client platforms, SSH cleanup requires normal exit or context cancellation.
- Over the daemon, `create` sends only the flags the user set. Unset flags take the
  daemon's defaults from `/etc/pooka/pookad.yaml`, not the client config.
- Over the daemon, `push` is limited to 16 MB per file. Use `--transport ssh` for
  larger files.

## 11. Name to VMID lookup

pooka stores the name as the container hostname. It finds a container by tag and
hostname. It never stores a name-to-VMID map on the client. This keeps Proxmox as the
only source of truth.

## 12. Transport

The CLI has two transports. Commands see only the `Backend` interface (section 13)
and must not depend on either.

SSH: the CLI runs `pct` over the system `ssh` binary so existing keys, agents and
config work. It enables SSH connection multiplexing (`ControlMaster`) so one handshake
serves every call in a command. This sits behind an interface named `Host` with
`Run(ctx, cmd)`, `CopyTo` and `CopyFrom`. Template builds always use SSH.

Daemon: the CLI is an HTTP and WebSocket client of `pookad` (section 16). The
`httpapi` backend maps each `Backend` method to a Sprites endpoint, or to a pooka
extension under `/pooka/v1` where Sprites has none: create with options, start,
stop and delete checkpoint. TTY exec puts the local terminal in raw mode and forwards
window size changes.

Section 8 gives the selection rule. Set `POOKA_DEBUG=1` to log every host call or
daemon request with its duration.

## 13. Backend interface

```go
type Backend interface {
    Create(ctx, name, opts) (Env, error)
    List(ctx) ([]Env, error)
    Get(ctx, name) (Env, error)
    Start(ctx, name) error
    Stop(ctx, name) error
    Destroy(ctx, name) error
    Exec(ctx, name, cmd, io) (exitCode int, err error)
    Push(ctx, name, local, remote) error
    Pull(ctx, name, remote, local) error
    Checkpoint(ctx, name, comment) (Checkpoint, error)
    ListCheckpoints(ctx, name) ([]Checkpoint, error)
    DeleteCheckpoint(ctx, name, id) error
    Restore(ctx, name, id) error
}
```

The LXC backend is the only implementation in phase 1. The QEMU backend in a later phase
implements the same interface. Section 18.6 and section 19.6 list the methods later
phases add.

## 14. Errors

- If the host is not reachable, say so and show the SSH error.
- If the template ID does not exist, say so and point to `scripts/build-template.sh`.
- If the storage is not thin, refuse to create and name the storage type.
- If a `pct` call fails, show its full stderr. Do not hide it.

## 15. Performance targets

Measure these on the real host before the first release. Record the numbers in
docs/benchmarks.md. First measurement on 2026-10-20: create 7.2 s, restore about 5 s,
all others within target.

| Operation | Target |
|---|---|
| clone + start + firstboot | under 5 s |
| start | under 2 s |
| checkpoint | under 3 s |
| restore | under 10 s |
| exec `true` | under 1 s |

## 16. Phase 2: the daemon

`pookad` runs on the host and serves the Sprites HTTP and WebSocket API. See ADR 0004
and docs/sprites-api/README.md for the endpoint map and the compatibility probe.

- Install with `scripts/install-daemon.sh <pookad binary>`. It writes
  `/etc/pooka/pookad.yaml`, generates `/etc/pooka/token`, and enables a systemd unit.
- Listens on `0.0.0.0:7700` by default. Plain HTTP. The LAN is the trust boundary.
- One bearer token. One organization, `local`.
- The official `sprite` CLI and SDKs target pooka with three environment variables:
  `SPRITES_API_URL=http://<host>:7700`, `SPRITE_TOKEN=<token>`, `SPRITE_ORG=local`.
- Implemented: sprites list, create, get, update (no-op), delete; checkpoint create,
  list, get, restore; exec over WebSocket with TTY, stdin and resize; exec over HTTP
  POST with framed output; filesystem read, write, list and chown; session list,
  kill and attach (section 19.2); services list, get, create, start, stop, restart
  and logs (section 19.1); ports watch (section 19.3); file watch (section 19.4);
  TCP proxy (section 19.5).
- pooka extensions under `/pooka/v1`, for the `pooka` CLI only (ADR 0005): create
  with `cores`, `memory_mb`, `disk_gb` and `ssh_pubkey`; start; stop; delete
  checkpoint; delete and signal a service. docs/sprites-api/README.md lists them.
- Not implemented, returns 501: policies, OAuth connections, the `control`
  channel.
- Exec sessions can outlive their client and take new clients, section 19.2.
- Status mapping: running is `running`; stopped is `cold`. No `warm`.
- `url` is the phase 3 URL, section 18, when the proxy is enabled. Without the proxy
  it is `http://<ip>:8080` while running and empty otherwise.
- The daemon runs commands locally; the LXC backend is unchanged. `POOKA_DEBUG=1` on
  the daemon logs every host call with its duration.
- The backend reads containers from `pct list` and the config files, never from the
  cluster resources endpoint, which lags several seconds behind changes.

## 17. Later phases

These are not part of phases 1 and 2. They set the direction.

- Phase 2b, done: the `pooka` CLI talks to `pookad` when `daemon_url` is set. See
  sections 8 and 12.
- Phase 3, section 18: a reverse proxy with a wildcard domain and TLS. A request to
  an environment's URL starts it. Idle environments stop after a timeout.
- Not planned: a tunnel or any other path from the internet to environment URLs.
  pooka stays on the LAN. ADR 0010 records the decision and what a user does on
  their own if they need a public URL.
- Phase 4, section 19: services, detached exec sessions, port and file watches and a
  TCP proxy. No agent inside the environment; ADR 0011.
- Phase 5: a QEMU backend on Proxmox, then a Firecracker backend beside Proxmox.

## 18. Phase 3: URLs, wake on request and idle stop

ADR 0008 and ADR 0009 record the decisions.

### 18.1 URLs

- Every environment has the URL `https://<name>-<org>.<domain>`. `org` is `local`.
- `domain` is a key in `/etc/pooka/pookad.yaml`. `pooka setup` defaults it to
  `<host-ip>.sslip.io`, with dots in the address replaced by hyphens. Any public
  resolver maps every name under that domain to the host. A user with a LAN DNS can
  set a shorter domain and add one wildcard record.
- The proxy routes on the first DNS label only. It splits the label at the last
  hyphen into name and org. It ignores the rest of the host name.
- The proxy forwards to port 8080 inside the environment. The port is fixed.
- The API reports the URL in the `url` field of every sprite response.

### 18.2 Proxy and TLS

- The proxy runs inside `pookad`. It listens on `proxy_listen`, default
  `0.0.0.0:443`. An empty value disables it. The 7700 listener does not change.
- The host name `api.<domain>` on the proxy listener serves the Sprites API over
  TLS. `pooka setup` sets `daemon_url` to `https://api.<domain>`.
- On first start pookad writes a CA and a wildcard certificate under
  `/etc/pooka/tls/`. `tls_cert` and `tls_key` in `pookad.yaml` replace them.
- pookad checks the certificate once a day while it runs. It renews the generated
  leaf when it has less than 30 days left, and reloads `tls_cert` and `tls_key`
  from disk. A renewal does not need a restart. A change to `domain` does.
- `pooka setup` copies the CA certificate to `~/.config/pooka/ca.pem` and prints
  the command that trusts it. The CLI uses `ca.pem` when the file exists.

### 18.3 Wake on request

1. The proxy looks the name up with `Backend.Get`. It caches the answer for 2 s.
2. If the environment is stopped, the proxy calls `Backend.Start`. One start runs
   per name. Other requests for the same name wait for it.
3. The proxy connects to port 8080 every 250 ms. On the first success it forwards
   the request.
4. After 30 s the proxy answers `502 Bad Gateway` with a plain text reason. A
   running environment with nothing on port 8080 gets the same answer at once.

### 18.4 URL auth

- `url_settings.auth` is `sprite` or `public`. Default `sprite`. The value lives in
  the container description JSON as `url_auth`. `PUT /v1/sprites/{name}` sets it.
- With `sprite`, a request must carry `Authorization: Bearer <token>` or the
  cookie `pooka_auth`. The cookie value is the hex HMAC-SHA256 of the host name
  with the token as key. A request with `?token=<token>` sets the cookie and
  redirects to the URL without the parameter. The proxy answers `401` otherwise.
- With `public`, the proxy skips the check.
- `pooka url <name>` prints the URL with the token appended. `--open` opens it in
  the browser. `--auth sprite|public` changes the setting.

### 18.5 Idle stop

- Activity for an environment is: a proxy request, an open exec session, a
  filesystem read or write, a checkpoint create or restore, a start, or a daemon
  start. The daemon keeps the time of the last activity in memory. Reads of
  information are not activity: `pooka ls`, `GET /v1/sprites/{name}` and checkpoint
  lists do not keep an environment awake.
- Every minute the daemon checks each running environment. If its last activity is
  older than its idle timeout, the daemon runs `ss -Htn state established` inside
  it. If the output is empty, the daemon stops the environment the way `pooka stop`
  does. It checks activity and open exec sessions again after the TCP probe.
  Activity that arrived during the probe prevents that stop. If TCP connections
  exist, the daemon records activity and checks again next minute.
- `idle_timeout` in `pookad.yaml` is the default for every environment. Default
  `30m`. `0` disables idle stop.
- An environment can carry its own `idle_timeout` in the description JSON. `0`
  opts out. `pooka create --idle-timeout <d>` sets it. `pooka idle <name> <d|off>`
  and `PUT /pooka/v1/sprites/{name}/settings` change it.
- Idle stop does not make a checkpoint.

### 18.6 Backend changes

`Env` gains `URLAuth` and `IdleTimeout`. `Backend` gains
`Update(ctx, name, Settings) error`, which writes those fields into the container
description. Both the LXC backend and the HTTP backend implement it.

### 18.7 Configuration keys added to pookad.yaml

```yaml
domain: 192-168-68-200.sslip.io
proxy_listen: 0.0.0.0:443     # empty disables the proxy
tls_cert: ""                  # optional, with tls_key; default is the generated pair
tls_key: ""
idle_timeout: 30m             # 0 disables
```

## 19. Phase 4: services, sessions, watches and TCP proxy

ADR 0011 records the decision. Phase 4 adds no agent inside the environment. pookad
runs standard tools inside the environment through `Backend.Exec`, and keeps session
state in memory. This section is the plan. It becomes behaviour slice by slice; the
handoff 0010 gives the order.

### 19.1 Services

A service is a command that the environment starts at boot and restarts when it
exits. pooka maps a service to one systemd unit inside the environment.

- Definition fields follow the Sprites `ServiceRequest`: `cmd`, `args`, `env`, `dir`,
  `needs`, `http_port`. A service name follows the environment name rule, section 9
  step 1.
- pookad writes `/etc/pooka/services/<svc>.json` with the definition and
  `/etc/systemd/system/pooka-<svc>.service` with the unit. Both live in the
  environment's filesystem. A checkpoint carries them. The daemon keeps no copy.
- The unit:

| Definition | Unit |
|---|---|
| `cmd`, `args` | `ExecStart=<cmd> <args...>`. systemd finds a bare `cmd` on the unit's `PATH`. |
| `env` | one `Environment=KEY=VALUE` per key, after `PATH` |
| `dir` | `WorkingDirectory=`. Default `/home/pooka`. |
| `needs` | `Requires=` and `After=` on `pooka-<need>.service` |
| always | `User=pooka`, `Wants=network-online.target`, `After=network-online.target`, `Restart=always`, `RestartSec=1`, `RestartSteps=5`, `RestartMaxDelaySec=30`, `StartLimitIntervalSec=0`, `StandardOutput=journal`, `StandardError=journal`, `WantedBy=multi-user.target` |

  The unit `PATH` is `/home/pooka/.local/bin:/home/pooka/.local/share/mise/shims:/usr/local/bin:/usr/bin:/bin`, so mise tools resolve.
- Create: validate, refuse 400 when a `needs` entry does not exist, write both files,
  `systemctl daemon-reload`, `systemctl enable`, `systemctl restart`. Then wait up to
  `duration` seconds, default 5, until the state is `running` or `failed`. A unit
  is active as soon as systemd forks it, so `running` counts only after it held
  for 0.5 s; a command that exits at once is reported as `failed`. Answer the
  `ServiceResponse` with that state. A second create with the same name replaces
  the definition and restarts the unit. The unit runs the command through
  `/usr/bin/env`, because systemd itself searches a fixed path without mise shims.
- Delete: refuse 409 while another service lists it in `needs`. Else
  `systemctl disable --now`, remove both files, `daemon-reload`.
- Start, stop, restart map to `systemctl start|stop|restart`. A stop does not restart
  the service until the next boot or a start. Stopping a service also stops the
  services that need it; systemd does that. Signal maps to `systemctl kill -s`.
- The Sprites start, stop and restart endpoints answer an ndjson stream:
  `stopping` and `stopped` with `exit_code` for a stop, `started` for a start, then
  the new log lines for `duration` seconds (default 5), then `complete`. Errors are
  `{"type":"error","data":"..."}` in the stream.
- State comes from `systemctl show`:

| `ActiveState` | `status` |
|---|---|
| `active` | `running`, with `pid` from `MainPID` and `started_at` from `ExecMainStartTimestamp` |
| `activating`, `reloading` | `starting`; with the sub-state `auto-restart`, `failed`, because `Restart=always` never settles in `failed` |
| `deactivating` | `stopping` |
| `inactive` | `stopped` |
| `failed` | `failed`, with `error` from `Result` and the exit status |

- Logs: `journalctl -u pooka-<svc> -o json`, with `-n <lines>` and `-f` for
  `duration`. Each line becomes one ndjson event with `type`, `data` and
  `timestamp` in milliseconds. The stream ends with a `complete` event. journald
  does not record whether a line came from stdout or stderr, so a service's own
  lines are all `stdout`. Lines with journald priority 3 or lower are `stderr`;
  those are systemd's own notes, such as a failed start. The journal also holds
  systemd's start and stop lines for the unit.
- `http_port`: at most one service per environment carries it. A second one gets
  409. pookad writes the port into the container description as `http_port`, so the
  proxy, section 18, forwards to it instead of 8080. Deleting that service clears it.
  A URL request wakes the environment and systemd starts the service. The proxy does
  not start a stopped service. It answers 502 and names the service.
- Services start at boot in dependency order. A restore starts the services in the
  checkpoint. A running service is not activity for idle stop, section 18.5; an
  established TCP connection inside is.
- API: the Sprites `services` endpoints. Delete and signal are pooka extensions:
  `DELETE /pooka/v1/sprites/{name}/services/{svc}` and
  `POST /pooka/v1/sprites/{name}/services/{svc}/signal` with `{"signal":"TERM"}`.
- CLI:

| Command | Action |
|---|---|
| `pooka services ls <name>` | list with status, pid and http port |
| `pooka services create <name> <svc> [--needs a,b] [--http-port p] [--env K=V]... [--dir d] -- <cmd> [args...]` | create or replace, then print the state after `--duration` |
| `pooka services rm <name> <svc>` | delete |
| `pooka services start\|stop\|restart <name> <svc>` | control |
| `pooka services logs <name> <svc> [-l lines] [-f]` | logs; `-f` follows until Ctrl-C, for up to 24 h. `-n` stays the environment name flag. |

The services commands work over both transports. Over SSH the LXC backend runs
the scripts directly; over the daemon the CLI calls the endpoints above.

### 19.2 Exec sessions

- The exec query parameter `max_run_after_disconnect` is a number of seconds.
  Default `0`: the process ends when the last client disconnects, ADR 0006. A value
  above zero keeps the session after the last client leaves. pookad keeps the
  process, its PTY and the last 1 MiB of output. It ends the process when the time
  runs out with no client attached. A client that attaches before then stops the
  timer.
- Every exec is a session from the start. Its first client is the owner. The
  process runs under a context of its own, not the request's, so clients come and
  go.
- Attach: WebSocket `GET /v1/sprites/{name}/exec/{id}`, or `GET .../exec?id=<id>`,
  the form the official CLI sends. pookad sends `session_info` with `is_owner`
  false, replays the buffer, then streams. Several clients can attach. Stdin,
  stdin EOF and resize from every client reach the process. An attach with a
  terminal size sends one resize so the program redraws. When the process ends
  every client gets the exit frame, the `exit` message and a normal close.
- `GET .../exec` lists detached sessions too. `is_active` is true while a client is
  attached or output arrived in the last 10 seconds. Kill is unchanged. An attach
  to an unknown id answers 404.
- A daemon restart ends every session: the host side of `exec` runs under
  `setpriv --pdeathsig KILL`, ADR 0006.
- CLI: `pooka exec --keep <duration>` and `pooka console --keep <duration>` set
  `max_run_after_disconnect`. In a TTY session with `--keep`, Ctrl-\ detaches.
  Ctrl-C of a `--keep` command detaches too; the process runs on. The CLI prints
  the session id and the `pooka attach` command. `pooka sessions ls [name]`,
  `pooka attach <name> <id> [--tty=false]` and `pooka sessions kill <name> <id>`
  manage sessions. `attach` returns the process exit code when it ends. These
  need the daemon transport. Over SSH the CLI refuses and says so, `--keep`
  included.
- `ExecOptions` gains `Keep`. Sessions are not part of the `Backend` interface;
  the daemon client implements `backend.SessionBackend` and the CLI asserts for
  it.

### 19.3 Ports watch

- WebSocket `GET /v1/sprites/{name}/ports/watch`. On connect pookad sends `port_list`
  with every TCP listener inside the environment. Then it sends `port_opened` and
  `port_closed` events, one per port. A stopped environment answers 409 before the
  upgrade; an unknown one 404. When a snapshot fails, every watcher gets
  `{"type":"error","message":"..."}` and the stream closes.
- pookad runs `ss -Hltnp` inside the environment as root once per second while at
  least one watcher is connected, and diffs the snapshots by port number. One loop
  serves every watcher of an environment; a watcher that joins a running loop gets
  the current snapshot at once. The loop ends with its last watcher. `pid` and the
  process name come from `ss`. Sockets on the same port, such as `0.0.0.0:22` and
  `[::]:22`, are one entry.
- `address` is `http://<ip>:<port>`. For the HTTP port, 8080 or `http_port`, it is
  the environment URL. A port bound to loopback only gets an empty address.
  Each message also carries two pooka fields: `process`, the name from `ss`, and
  `loopback`. The address uses the IP, URL and `http_port` as of the connect.
- A ports watch is a read, not activity for idle stop (ADR 0013).
- Backend gains `Ports(ctx, name) ([]Port, error)`; `internal/guest` runs and
  parses `ss`. The daemon owns the loop. The daemon client also implements
  `backend.PortWatcher`, a stream of the events above; `Ports` over the daemon is
  the first `port_list` of a watch.
- CLI: `pooka ports <name> [--watch]` prints port, pid, process and address. With
  `--watch` it prints one row per port with an event column: `listen` for the
  first list, then `opened` and `closed` rows until Ctrl-C.
  Over the daemon the watch is the stream; over SSH the CLI polls `Ports` once per
  second and diffs, so both transports have it.

### 19.4 File watch

- WebSocket `GET /v1/sprites/{name}/fs/watch`. The first client message is
  `{"type":"watch","paths":["src"],"recursive":true,"workingDir":"/home/pooka"}`.
  A relative path is under `workingDir`, default `/home/pooka`. A missing or wrong
  first message, or none within 10 s, gets one error event and a close. A stopped
  environment answers 409 before the upgrade.
- pookad runs `inotifywait -m -q -e create,modify,close_write,delete,moved_to,moved_from,attrib --format '%e|%w%f'`
  with `-r` when `recursive` is true, inside the environment as root, through
  `Backend.Exec`. Each line becomes `{"type":"event","event":"create|modify|delete|rename|attrib","path":"...","timestamp":"<RFC 3339>","isDir":bool}`.
  `MODIFY` and `CLOSE_WRITE` are both `modify`, so one save can give two events.
  `MOVED_FROM` and `MOVED_TO` are both `rename`, one for each name. `path` is
  absolute. `size` is omitted. Errors become `{"type":"error","message":"..."}`
  and close the stream.
- The watch ends when the client disconnects. ADR 0006 ends `inotifywait`. When
  `inotifywait` ends by itself, because every watched path is gone or the
  environment stopped, the client gets an error event that says so.
- The template has the `inotify-tools` package. An environment without it gets one
  error event that names the package.
- A file watch is a read, not activity for idle stop (ADR 0013).
- Backend gains `WatchFiles(ctx, name, WatchOptions, func(FileEvent)) error`;
  `internal/guest` runs and parses `inotifywait`. The daemon client streams the
  WebSocket; the LXC backend runs it directly, so both transports have it.
- CLI: `pooka watch <name> <path>... [--no-recursive]` prints one line per event:
  time, event, path, with `/` after a directory. A relative path is under
  `/home/pooka`. Ctrl-C ends it. The first argument is always the name: with an
  active environment from `pooka use`, pass it as `-n <name>`.

### 19.5 TCP proxy

- WebSocket `GET /v1/sprites/{name}/proxy`. An unknown environment answers 404
  before the upgrade. The first text message is `{"host":"localhost","port":5432}`
  and must arrive within 10 s. `host` must be empty, `localhost`, `127.0.0.1` or
  `::1`; it means the environment. Any other host, a port outside 1 to 65535 or a
  malformed message closes the socket with code 1008 and a reason. pookad wakes a
  stopped environment as in section 18.3 through the same start-once code as the
  URL proxy, dials `<ip>:<port>`, then relays binary frames both ways. A dial
  failure closes with code 1011 and the reason, for example `nothing listens on
  port 9 in dev1`. The tunnel ends when either side closes.
- A tunnel is activity for idle stop when it opens and when it ends. While it is
  open the TCP connection inside the environment blocks idle stop (section 18.5).
- CLI: `pooka proxy <name> <local>[:<remote>]...` listens on `127.0.0.1:<local>`
  for each mapping and opens one WebSocket per accepted connection. A single
  number maps the same port on both sides. Local port `0` picks a free port. The
  command prints each listener, then runs until Ctrl-C. A rejected tunnel prints
  the daemon's reason on stderr and closes that connection only. A local client
  that stops sending still gets the answer: the inside gets a half-close, and the
  tunnel ends when the inside stops sending. The first argument is always the
  name: with an active environment from `pooka use`, pass it as `-n <name>`.
  Daemon transport only: over SSH the command fails and prints the `ssh -N -L <local>:localhost:<remote>
  <name>.pooka` command to use instead.
- The `control` channel stays 501.

### 19.6 Backend changes

```go
Services(ctx, name) ([]Service, error)
PutService(ctx, name, ServiceSpec, wait) (Service, error)
DeleteService(ctx, name, svc) error
ControlService(ctx, name, svc, ServiceAction) (Service, error)   // start, stop, restart, signal
ServiceLogs(ctx, name, svc, LogOptions, func(LogLine)) error
Ports(ctx, name) ([]Port, error)
WatchFiles(ctx, name, WatchOptions, func(FileEvent)) error
```

`Env` and `Settings` gain `HTTPPort`. `Update` writes it. Sessions and the TCP proxy
need no backend method; the daemon builds them on `Exec` and a dial.

The service, ports and file watch implementations live in `internal/guest`. The
package takes an exec function, not a hypervisor handle (ADR 0011). The LXC backend
passes its own `Exec`. Errors that the daemon must map to a status come from
`backend.NotFoundError`, `backend.ConflictError` and `backend.InvalidError`, which
keep their message and match `ErrNotFound`, `ErrExists` and `ErrInvalid`.

### 19.7 Performance targets

| Operation | Target | Measured 2026-11-19, over SSH |
|---|---|---|
| service create, to `running` | under 3 s plus the command's own start time | 3.8 s with `http_port`; about 2 s of that is the `pct set` of the description |
| service list | under 1 s | 0.97 s |
| ports snapshot | under 100 ms | |
| first file event after a change | under 1 s | |
