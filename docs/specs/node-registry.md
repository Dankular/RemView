# Node registry (hub)

## Scope

A hub lists enrolled machines (nodes). A user picks one and connects, with media and input flowing peer to peer over the pinned-DTLS session. The hub only brokers: identity, presence, signaling and relay credentials. It never sees session keys, video or input. Implementation: `runtime/hub`, `runtime/hubclient`, `runtime/cmd/remview-hub`, and the `remview node` commands.

## Identity and trust

- **Node ID**: a short name (`[A-Za-z0-9._-]`, up to 128). **Bearer token**: 32 random bytes, hex. The hub stores only the SHA-256 of the token.
- **Session identity**: the node's DTLS key from `remview identity`. Its fingerprint is exchanged through the hub's signaling and pinned by the peer, so a hub cannot read or alter a session; it can only refuse to introduce nodes.
- **Hub trust**: nodes pin the SHA-256 of the hub's TLS certificate (`remview-hub fingerprint`). The hub creates a self-signed ECDSA P-256 certificate on first start. There is no CA and no domain requirement.

## Enrollment

1. **Approved list.** `remview-hub node add` creates a node and prints its token.
2. **Pairing code.** `remview-hub node code` prints a single-use 8-character code, valid 10 minutes, bound to one node ID, name, role and controller list. The node runs `remview node enroll --hub URL --pin FP --code CODE`; the hub burns the code and returns the node ID and token. Enrollment is rate-limited to 10 attempts per minute per source address.

`remview-hub node allow --target HOST --controller NODE` adds a permission; `node revoke` deletes a node and every permission that names it. The server reloads `hub.json` when it changes, so administration needs no restart.

## Permissions

A **host** node lists its **controllers**. A node may control only hosts that list it. The hub resolves the role for a pair from this list: the side that lists the other is the host. A pair that permits both directions, or neither, is refused.

## API (HTTPS)

| Endpoint | Auth | Purpose |
| --- | --- | --- |
| `POST /v1/enroll` | pairing code | Redeem a code for node ID and token |
| `GET /v1/nodes` | node | Hosts the caller may control, with online state, and the caller's own controllers |
| `GET /v1/ice` | node | STUN and TURN servers with 10-minute credentials, shaped as `session.ICEOptions` |
| `GET /v1/signaling` (WSS) | node | Pairing exchange with `X-RemView-Peer` naming the other node |

Requests authenticate with `X-RemView-Device` and `Authorization: Bearer`. The signaling endpoint reuses the existing pair exchange (`runtime/signaling`), one instance per host and viewer pair, so its offer, answer, fingerprint and capability checks are unchanged. Capabilities now include keyboard and mouse.

## Presence

A host is online for 75 seconds after its last pairing wait began. The host agent waits up to 60 seconds per exchange and starts a new one at once, so a running host stays online. A host with several controllers runs one wait per controller; the first viewer to arrive wins and the other waits are cancelled.

## Operation

State lives in the data directory: `hub.json` (nodes and codes), `cert.pem` and `key.pem`, `turn.secret`. Run it as an unprivileged user under systemd with `MemoryMax`. Ports: TCP 443 (HTTPS; moved from 8444 on 2026-12-04 after GameBond was stopped on sw01, the unit grants `CAP_NET_BIND_SERVICE`), UDP 3478 (STUN/TURN), UDP 49152-49252 (relay allocations). The GameBond container is stopped, not deleted, with its restart policy set to `no`.

## Decisions taken (formerly open)

- Bearer tokens plus certificate pinning, not per-node signing keys: simpler to enroll and revoke, and sessions are still end to end authenticated by the DTLS fingerprints.
- Registry storage is a JSON file, not a database: the node count is small and administration is by CLI.
- Operator UI: the CLI. A web UI is not planned.
- Host and viewer roles are separate per pair; one machine can be both toward different peers.

## Audit log

`audit.log` in the data directory (mode 600) records JSON lines for `enrolled`, `enroll_failed`, `signaling_denied` and `viewer_connect` with time, node, peer and remote address. Covered by `TestAuditLog`. It records connection requests, not session durations.

## Not yet built

Token rotation, audit log rotation, and session end records. Per-session consent is tracked in [remote input](remote-input.md#safety).

## Host liveness during pairing

A host waiting for a viewer keeps a read pending on its signaling socket, so a host that exits is released at once. Before this (found 2026-12-04), a dead host stayed registered until the 60 s pairing timeout: a restarted host was refused as already connected and a viewer was matched with the dead one, failing with "pairing did not complete". Covered by `TestDeadHostIsReleased`; verified live on sw01 by killing a host, restarting it immediately and joining on the first attempt.
