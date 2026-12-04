# Relay

## Scope

Fallback transport when no direct ICE path works, and an optional policy. The relay forwards the already end-to-end encrypted DTLS session, so it cannot read or alter media or input.

## Modes

Chosen per node with `--transport`.

| Mode | Behavior |
| --- | --- |
| `direct` | Host and STUN candidates only; fail if no path |
| `auto` (default) | Gather host, STUN and relay candidates; ICE picks the best path |
| `relay` | Relay candidates only, to hide addresses or get past hostile NATs |

## Implementation

`runtime/hub/relay.go` runs a TURN server on `pion/turn` inside the hub process. The same UDP port answers STUN, so the hub supplies the nodes' STUN server too. On sw01 (195.154.119.136): UDP 3478, relay allocations UDP 49152-49252, and only UDP is relayed because the session transport is UDP.

## Credentials

TURN REST scheme: username `expiry:node_id`, password the base64 HMAC-SHA1 of the username with the hub's secret, 10 minutes. Only an authenticated node gets them from `GET /v1/ice`; revoking a node stops renewal. The server rejects expired or malformed usernames.

## Abuse limits

The permission handler refuses peers that are loopback, private, link-local, multicast or unspecified, so the relay cannot be used to reach the hub's own networks. `AllowPrivatePeers` lifts this for tests and LAN-only deployments. Allocation lifetime is 10 minutes and the port range is 101 ports.

## Verified

- Automated: `runtime/hub` runs enrollment, signaling, credentials and a relay-only session with a keyboard and mouse edge delivered across it.
- Deployed on sw01 as `remview-hub.service`: the hub answers locally and on its public address, and STUN replies from the relay port.
- Live relay-only session (2026-12-02): two Linux nodes on sw01 enrolled by pairing code, paired through the hub with `--transport relay`, and the viewer received 180 of 180 HEVC access units over `ICE relay to relay UDP` via the public relay address (RTT about 1.3 ms, zero loss). This exercises the TURN allocation, credentials and permission handler on the real address, but both nodes shared one host, so it says nothing about NAT traversal or WAN latency.

## Known limit on the development PC

On 2026-12-04 the hub moved to TCP 443 and GameBond was stopped on sw01; 443 answers from the development PC without a tunnel. The note below describes the earlier state. The development PC runs GameBond with ProxiFyre. From that PC, TCP connections to sw01 on 8444 and UDP to 3478 are reset or dropped (connect succeeds, data does not), while the same checks on sw01 pass. Port 9443 works, so this is the PC's path, not the hub. Validation from that PC used an SSH tunnel to the hub and `--transport direct`; a relay session between nodes on genuinely different networks is still untested. Nodes on ordinary networks are not affected.

2026-12-04 recheck: sw01's INPUT policy is ACCEPT with no rule touching 3478, and the hub listens on it, so the drop is on the development PC's path (ProxiFyre) or upstream of it, not in sw01's firewall. tcpdump is not installed on sw01, so arrival of the packet was not observed.

## Not yet measured

Added latency and CPU for relay-only sessions on sw01's 2 vCPUs, and monthly traffic allowance (unknown). Measure both before making `relay` the default for any node.
