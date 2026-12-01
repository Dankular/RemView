# DTLS session specification

## Reference evidence

Parsec documents DTLS 1.2 with AES-128 and peer certificate validation through its backend. The `150-104a` DLL contains DTLS handshake, encryption, decryption, and peer-fingerprint verification strings. Parsec documents endpoint discovery over STUN, exchange over its signaling API, and bilateral UDP connectivity attempts. These observations establish the architecture. RemoteView defines its own pairing messages, trust boundary, and protocol identifier below. [Parsec security](https://support.parsec.app/hc/en-us/articles/32361366289940-Security-At-Parsec) · [Parsec connection sequence](https://support.parsec.app/hc/en-us/articles/32361410290324-Components-and-Connection-Sequence) · [Artifact evidence](README.md)

## Signaling and path selection

Use a WSS signaling service with normal server certificate and hostname verification. Each endpoint authenticates to the service and presents a paired device identity. The service delivers a session offer only to an authorized host. Once the host accepts, authorization binds exactly one host and viewer, their allowed capabilities, and each side’s ephemeral DTLS leaf certificate fingerprint. Media and input start after pairing, path selection, and mutual DTLS authentication complete.

Signaling uses JSON objects with `v=1` and `type`. All messages carry `session_id` after the service accepts the initial offer request. A `session_id` is a service-generated, unpredictable 128-bit value encoded as 32 lowercase hex characters. The service authoritatively attaches `from`, `to`, and `role` to peer-delivered messages. Peer identifiers are opaque UTF-8 strings of at most 128 bytes. The following fields are required for each type.

| `type` | Fields | Meaning |
| --- | --- | --- |
| `offer` | `to`, `fingerprint_sha256`, `ice_ufrag`, `ice_pwd`, `capabilities` | Viewer requests an authorized session. `capabilities` is a unique subset of `video`, `gamepad`, `audio`. Before forwarding, the service adds `session_id`, `from`, `role=viewer`, and `expires_at` as Unix seconds. |
| `answer` | `session_id`, `fingerprint_sha256`, `ice_ufrag`, `ice_pwd`, `capabilities` | Host accepts a subset of the offered capabilities. The server binds both fingerprints and roles to the accepted session. |
| `candidate` | `session_id`, `candidate` | One RFC 8839 `candidate` attribute value, without `a=candidate:`. Only UDP component 1 candidates are valid in v1. Maximum 64 candidates per peer. |
| `ice_end` | `session_id` | The sender has finished gathering candidates for this session. |
| `close` | `session_id`, `reason` | End the offer or session. `reason` is `declined`, `timeout`, `revoked`, or `closed`. |

Fingerprints are 64 lowercase hex characters representing SHA-256 of the DER-encoded leaf certificate. Each endpoint generates a fresh ECDSA P-256 leaf certificate and private key for the session. Private keys stay on their endpoint. ICE credentials follow RFC 8445. The offer expires after 60 seconds, with one acceptance allowed. Following acceptance, allow 15 seconds for a nominated ICE pair and 10 more seconds for DTLS. Enforce a 16 KiB signaling message cap and reject unrecognized versions, duplicated JSON keys, invalid field types, and candidate messages from nonmembers. Redact secrets and complete fingerprints from normal logs.

The viewer is ICE controlling and the host is ICE controlled for the initial offer. Both gather host and STUN server-reflexive candidates. Prefer a nominated direct UDP pair and allow authenticated TURN relay candidates when needed. DTLS runs end to end across either path. ICE performs connectivity and consent checks. Dispatch STUN, TURN framing, and DTLS using standards-based demultiplexing, with the accepted candidate pair controlling which DTLS traffic is delivered to the session. [ICE](https://www.rfc-editor.org/rfc/rfc8445) · [SDP ICE candidate syntax](https://www.rfc-editor.org/rfc/rfc8839) · [TURN](https://www.rfc-editor.org/rfc/rfc8656) · [Packet demultiplexing](https://www.rfc-editor.org/rfc/rfc7983)

## DTLS association

| Setting | RemoteView v1 |
| --- | --- |
| Roles | Viewer is the DTLS client. Host is the DTLS server. |
| Wire version | DTLS 1.2 for the initial profile. Use a maintained DTLS library. |
| Cipher suite | `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256` with P-256 support. |
| Application protocol | ALPN `remview/1`. |
| Peer authentication | Mutual certificates. Both sides verify the peer’s presented leaf against the fingerprint of the authorized session using a constant-time comparison, enforce validity and key usage, and require proof of possession through the DTLS handshake. The WSS service is trusted for binding the fingerprint to the authorized identity. |
| Session state | One new full handshake per pairing. Session resumption, early application data, renegotiation, and in-place migration are disabled in v1. |
| Record handling | Require authenticated decryption and record replay protection. Parse application bytes only after the verified association is ready. |

Bound outer UDP payloads to 1,200 bytes when the path permits. Account for DTLS and TURN overhead before setting the effective send size. A RemoteView application record contains one complete transport packet of at most 1,152 plaintext bytes, or less when the usable path size demands it. The packet layer adapts video fragmentation to that limit. Permit DTLS handshake fragmentation as defined by the library and the protocol. [DTLS 1.2](https://www.rfc-editor.org/rfc/rfc6347) · [Application protocol negotiation](https://www.rfc-editor.org/rfc/rfc7301)

On close, trust failure, consent failure, or path loss, stop application traffic, neutralize controllers, and release the association. Resume through a new offer, ICE nomination, and full handshake with fresh fingerprints and traffic state. Network workers can block on socket readiness and DTLS handshake timers. Capture and input sampling use bounded handoff queues independent of these operations.

## Acceptance evidence

- Establish direct LAN, NAT traversal, and TURN fallback sessions with test endpoints. A passive authorized UDP capture can establish endpoint, handshake, size, timing, and relay behavior. The protected media payload is verified through endpoint telemetry.
- Verify mutual certificate checks by changing the offered fingerprint, replaying a previous offer, changing the peer address, omitting the peer certificate, and selecting an unsupported cipher or ALPN. Each attempt must end before media or input is accepted.
- Verify application bytes are rejected before the handshake finishes, on replay, and after session closure. Verify path failure closes the association, stops traffic, and neutralizes gamepad state.
- Run loss and reordering during the handshake. Confirm bounded retries, no raw-frame queue growth, and clean cancellation at each deadline.
