# Benchmarks

Measured with `scripts/bench.sh` and manual runs on the real host. Update this file when
the numbers change.

## 2026-10-20, host `proxmox`, PVE 8.4.1, LVM-thin on `local-lvm`

Host: 24 cores, 31 GB RAM, kernel 6.8.12-10-pve. Template 9000, 16 GB thin, Ubuntu 24.04,
4.1 GB used after provisioning.

| Operation | Measured | Target (SPEC §15) | Status |
|---|---|---|---|
| clone (linked) | 1.85 s | | |
| start | 2.04 s | under 2 s | borderline |
| wait until systemd ready | 2.17 s | | |
| firstboot | 1.14 s | | |
| **create total** (clone + start + ready + firstboot) | **7.2 s** | under 5 s | missed by 2 s, acceptable for phase 1 |
| exec `true` (via ssh + pct exec) | 0.56 s | under 1 s | ok |
| checkpoint (`pct snapshot`, container running) | 0.92 s | under 3 s | ok |
| rollback (`pct rollback`) | 0.89 s | | |
| start after rollback, naive | 44 to 48 s | | see below |
| start after rollback, with `clear_mmp` | 2.02 s | | |
| **restore total** (stop + rollback + clear_mmp + start) | **6.8 s** (bench.sh re-run) | under 10 s | ok |
| stop (`pct stop`) | 1.9 s | | |
| shutdown (`pct shutdown`) | 2.5 s | | |
| destroy | 2.75 s | | |

## Finding: ext4 MMP makes a rolled-back volume wait 43 s to mount

Proxmox formats LVM-thin container volumes with the ext4 `mmp` feature (multi-mount
protection). A snapshot of a mounted filesystem carries an MMP block that says "in use".
When the rolled-back volume is mounted, the kernel waits out the protection interval:

```
EXT4-fs warning (device dm-13): ext4_multi_mount_protect:328: MMP interval 42 higher than expected, please wait.
```

Checked and ruled out: `fsck` (not running), `sync` before snapshot (no change),
`fsfreeze` before snapshot (no change), snapshot of a stopped container (fast, 2 s,
because the MMP block is clean).

Fixes measured:

| Fix | Cost | Start after rollback |
|---|---|---|
| `tune2fs -f -E clear_mmp <lv>` after rollback, before start | 0.04 s | 2.02 s |
| `tune2fs -O ^mmp <lv>` once per volume | 11 s once | 2.03 s |

Decision: run `clear_mmp` in the restore path. See ADR 0003. ZFS subvolumes are not ext4
and do not have this problem.

## Where create time goes

Start (2.0 s) and waiting for systemd (2.2 s) dominate. Candidates to cut later: trim
template services, mask units that are not needed in a container, shrink firstboot.

## 2026-10-20, first end-to-end run of the Go CLI

`pooka create` measured 33.5 s with `POOKA_DEBUG=1`. Breakdown:

| Step | Time | Note |
|---|---|---|
| `pct resize rootfs 32G` | 23.4 s | template was 16 GB. Fix: build template at 32 GB, skip resize. |
| each `pct` call | 0.55 s | perl startup. SSH itself is 0.01 s with multiplexing. |
| `pct exec` vs `lxc-attach` | 0.57 s vs 0.007 s | exec, firstboot and the ready wait now use lxc-attach. |
| `pct clone` | 1.2 s | |
| `pct start` | 2.0 s | |

After the template rebuild at 32 GB: `pooka create` 8.7 s end to end (resources 0.9,
config 0.6, clone 1.2, set 0.6, config 0.6, start 2.0, systemd ready wait 2.5, firstboot
0.5). Remaining fat: the four `pct` calls at 0.55 s each, and the systemd wait.

## 2026-10-21, through the daemon

`sprite create` via the official CLI against pookad on the host: 7.9 s. The daemon runs
`pct` locally, so the SSH round trips of the CLI path are gone; what remains is pct's
own startup per call and the systemd ready wait.

## 2026-10-21, pooka CLI over both transports (phase 2b)

Wall-clock from the dev box (LXC 111 on the same host), one run each, container
running unless noted. Same code path on the host for both transports.

| Operation | SSH | Daemon | Note |
|---|---|---|---|
| create | 8.3 s | 7.9 s | |
| checkpoint | 1.6 s | 3.5 s | daemon: `Get` before the stream (0.7 s) and the checkpoint list after it (1.3 s) to learn the id, per ADR 0005 |
| restore | 7.2 s | 7.7 s | |
| stop | 2.7 s | 2.7 s | |
| start | 2.7 s | 2.7 s | |
| exec `id` | under 1 s | under 1 s | |

Checkpoint over the daemon misses the 3 s target by 0.5 s. Two fixes are available
when it matters: drop the extra `Get` in the daemon's checkpoint handler, or put the
new id on the stream's `complete` event as an extra field and skip the list.

## 2026-10-22, phase 3: URLs, wake on request, idle stop

Same host. pookad built from the phase-3 branch, proxy on 443 with the generated CA,
domain `192-168-68-200.sslip.io`. Measured from the dev container (LXC 111) with
`curl --cacert ca.pem` and `POOKA_DEBUG=1`.

| Operation | Measured | Target (SPEC §18) | Status |
|---|---|---|---|
| `pooka ls` over TLS at `api.<domain>` | 0.66 s | | same as plain HTTP on 7700 |
| URL request, running environment, cookie auth | under 0.1 s | | |
| URL request, `?token=` sets the cookie and redirects | 1 redirect | | |
| **wake by URL request** (stopped, python http.server as a systemd unit) | **4.3 to 9.6 s** (two runs) | under 30 s, then 502 | ok |
| second request, environment running | 0.004 s | | |
| `ssh <name>.pooka hostname`, running (ProxyCommand `pooka ssh-proxy`, 2026-10-23) | 0.97 s | | one daemon lookup plus the SSH handshake |
| `ssh <name>.pooka hostname`, stopped (wake, then sshd) | 4.6 s | | |
| `pooka create --idle-timeout 2m` | 9.5 s | | create unchanged |

The wake time is `pct start` (about 2.7 s) plus the container's boot to the point
where the service listens on 8080 plus DHCP. The proxy polls the port every 250 ms, so
the wait is the service's own start time, not a timer.

The idle loop's connection check, `ss -Htn state established` run as root inside the
container, lists an open SSH login from the LAN as one established line and nothing
once the login ends. See the idle stop live check in handoff 0007.

## 2026-10-26, custom domain on a LAN DNS

Handoff 0009 item 1. The host moved from `192-168-68-200.sslip.io` to
`pooka.piforge.internal`, served by an AdGuard instance on the LAN with one wildcard
record, `*.pooka.piforge.internal` to the host address. Steps: set `domain:` in
`/etc/pooka/pookad.yaml`, then `pooka setup --yes` on the client. Setup reinstalled
pookad v0.4.0, kept the host's pookad.yaml, read the installed domain back, and
wrote `daemon_url: https://api.pooka.piforge.internal` into the client config. No
code change was needed.

| Check | Result |
|---|---|
| pookad start | issued a new leaf for `*.pooka.piforge.internal`, `api.pooka.piforge.internal` and the apex, from the existing CA |
| `pooka ls` at `https://api.pooka.piforge.internal` with the old `ca.pem` | ok; URLs print with the new domain |
| URL with `?token=` | one redirect, cookie set, 200 from the server on 8080 |
| URL without auth | 401 |
| URL of a stopped environment | started it; 502 after 30 s because nothing listened on 8080 after the cold boot, as SPEC 18.3 says |

The CA does not change with the domain, so clients keep their `ca.pem`. Only
`daemon_url` moves, and `pooka setup` does that. One cosmetic gap: before setup reads
the host's domain, it still prints the sslip default in its explanation line.

## 2026-11-19, services (phase 4 slice 1) over SSH

Environment `p4-svc` from template 9001. Every command ran with `--transport ssh`
from the dev box, so each number includes SSH round trips that the daemon does not pay.

| Operation | Time | Note |
|---|---|---|
| `services create web --http-port 8000 -- python3 -m http.server 8000` | 3.8 s | list for the port check, the put script, then `pct set` for the description, about 2 s |
| `services ls` with three services | 0.97 s | one list script run |
| `pooka start`, then all services running | 2.7 s to start; services up within 3 s | systemd starts enabled units in dependency order |

Findings: a command that does not exist settles in `auto-restart` with status 127
and is reported as `failed` with the restart count. journald records no stream, so a
service's stderr lines arrive as `stdout`. Deleting the three services left no unit,
no definition and no `http_port` in the description.

## 2026-12-07, services over the daemon

Dev pookad from the same branch on the host, template 9001, environment `p4-svc`
with `web` (`python3 -m http.server 8000`, `http_port` 8000) and `worker` (needs
`web`). Wall-clock from the dev box over `https://api.pooka.piforge.internal`.

| Operation | Time | Note |
|---|---|---|
| `create p4-svc` | 8.5 s | unchanged |
| `services create web --http-port 8000` | 3.7 s | includes the `pct set` for the description |
| `services create worker --needs web` | 2.4 s | no description write |
| `services stop`, `start` | 2.1 s each | |
| `services restart` | 2.9 s | |
| `services delete web` (last one, held the port) | 3.7 s | clears `http_port` with `pct set` |
| URL request through the proxy | 1.4 s first, then under 0.1 s | the first request takes the cookie redirect |

Checks that passed: the proxy served the `http.server` listing on port 8000 and
the `web` log showed the request from the host; `GET /v1/sprites/p4-svc` carried
`pooka.http_port: 8000` while `web` existed and no port after the delete, and the
502 text named port 8080 again; stop of `web` also stopped `worker`; the raw
ndjson streams had the SPEC 19.1 shape (`stopping`, `stopped` with `exit_code`
15 after TERM, `started`, `stdout` lines during the window, `complete`); `logs`
with `lines=2&duration=3` returned the two last lines, then the live ones; a bad
service name answered 400 and an unknown one 404; `signal HUP` restarted the
worker within the auto-restart rules; a delete of `web` while `worker` needed it
answered 409.

Found and fixed in that session: the signal answer carried only the service name
and the state. The control script now prints the definition too, so every
control answer has the full ServiceResponse shape.

## 2026-12-14, ports (phase 4 slice 3) over SSH

Environment `p4-ports` from template 9001, `--transport ssh` from the dev box.

| Operation | Time | Note |
|---|---|---|
| `pooka ports` | 2.1 s | `Get` plus one `ss -Hltnp` through `lxc-attach`; SSH round trips dominate, `ss` itself is milliseconds |
| `pooka ports --watch`, a listener opening on 7777 | `opened` within the next one-second poll, `closed` likewise | the CLI polls over SSH; the daemon stream was not checked live |

The snapshot merged `0.0.0.0:22` and `[::]:22` into one line, gave the resolver and
postfix on loopback no address, and the service on 8000 `http://<ip>:8000`.

## 2026-12-14, file watch (phase 4 slice 4) over SSH

Environment `p4-ports`, `--transport ssh` from the dev box. `pooka watch p4-ports src`
while another exec wrote, made a directory and deleted, run at 18:38:31.9:

```text
18:38:32 create  /home/pooka/src/live.txt
18:38:32 modify  /home/pooka/src/live.txt
18:38:32 modify  /home/pooka/src/live.txt
18:38:32 create  /home/pooka/src/newdir/
18:38:32 delete  /home/pooka/src/live.txt
```

Events arrive within the same second. With `inotifywait` moved away the command
fails at once with the message that names `inotify-tools`; a missing path fails
with the `inotifywait` error. The daemon stream was not checked live.
