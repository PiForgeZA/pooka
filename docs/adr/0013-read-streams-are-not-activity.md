# 0013: Read-only streams do not keep an environment awake

Status: accepted
Date: 2026-12-14

## Context

ADR 0009 defines activity for idle stop: a proxy request, an open exec session, a
filesystem read or write, a checkpoint create or restore, a start. Reads of
information are not activity: `pooka ls`, `GET /v1/sprites/{name}` and checkpoint
lists do not keep an environment awake.

Phase 4 (ADR 0011) adds long-lived streams that only read: service logs
(SPEC 19.1), the ports watch (SPEC 19.3) and the file watch (SPEC 19.4). Each one
runs a process inside the environment through `Backend.Exec`: `journalctl -f`,
`ss` once per second, `inotifywait -m`. Under the letter of ADR 0009 an open exec
session is activity, so a dashboard that watches ports, or an editor that watches
files, would keep an environment awake for as long as it is open.

The TCP proxy (SPEC 19.5) is different: a tunnel carries the user's own traffic
into the environment and holds a TCP connection inside it.

## Decision

A stream that only reads is not activity. Service logs, the ports watch and the
file watch do not touch the activity time, and the exec they run inside the
environment is not an exec session for the idle check. The daemon's idle loop may
stop an environment under such a stream. The stream then ends with an error event
that names the cause, and the client reports it.

A TCP proxy tunnel is activity when it opens and when it ends. While it is open,
the established TCP connection inside the environment blocks idle stop by the
rule in ADR 0009, so no extra handling is needed.

Every WebSocket exec on `GET /v1/sprites/{name}/exec` stays an exec session and
stays activity, as ADR 0009 says.

## Consequences

- An environment with only watchers attached stops at its idle timeout. The
  watchers see `error` and must reconnect after the next wake. This matches
  Sprites, where a sleeping sprite drops its watch streams.
- `activityPatterns` in `internal/daemon/activity.go` is the list of routes that
  are activity. A new route is not activity until it is added there.
- ADR 0009 stays accepted. This ADR refines its list; it does not replace it.
