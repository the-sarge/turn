# the-sarge/turn

`the-sarge/turn` is GridSwarm's owned, single-purpose TURN client library. It provides the UDP allocation path used by wiremux and intentionally omits Pion TURN's server, TCP allocation, examples, and deployment surface.

## Install

This module requires Go 1.27 or later. Request an explicit version from your module directory.

```sh
go get github.com/the-sarge/turn/v5@v5.3.3
```

`v5.3.0-gs.1` is the last tag carrying the `-gs` pre-release suffix; later releases are plain semver tags (see [the plain-semver tags ADR](docs/adr/2026-08-20-plain-semver-tags.md)). Go selects the highest version required by your module graph, so another dependency can raise the selected version. This repository is an owned library rather than an upstream-compatible fork; API removal and divergence are expected between milestone versions.

See the [changelog](CHANGELOG.md) for release notes and the [release runbook](docs/release.md) for publication steps.

## Using the client

1. For IPv4, open a UDP socket with `net.ListenPacket("udp4", ":0")`. The client chooses the relay family from the local UDP address. A wildcard `"udp"` socket that reports `::` requests an IPv6 relay even with an IPv4 server. You own this `net.PacketConn` for the lifetime of the client.
2. Call `turn.NewClient` with a pointer to a [`turn.ClientConfig`](client.go) containing `Conn`, `Server`, `Username`, and `Password`. Set `Server` to a `netip.AddrPort` with a unicast IP literal, no zone, and a nonzero port. Use an unmapped IPv4 address for an IPv4 server.
3. **Before calling `Allocate`, start a receive loop in a separate goroutine.** Size `buf` for a complete TURN datagram including framing (for example, 65,535 bytes). Read datagrams with `n, from, err := conn.ReadFrom(buf)`. Exit the loop when the socket closes. For each successful read, check that the UDP source has no zone and matches the server IP and port. Unmap IPv4-mapped IPv6 source addresses for the comparison. Pass each matching datagram and its original source to `client.HandleInbound(buf[:n], from)`. Keep the loop running to process replies, refreshes, and relayed data. Without it, even the first request can time out.
4. Call `client.Allocate(ctx)` to obtain an [`*turn.Allocation`](allocation.go). Use `alloc.RelayedAddr()` to get the address peers can send to.
5. Supply a zone-free unicast `netip.AddrPort` with a nonzero port for `peer`. The client unmaps IPv4-mapped IPv6 peers. Preparation fails locally if the resulting IP family differs from that of `alloc.RelayedAddr()`. Both preparation and writing reject invalid addresses with `turn.ErrInvalidPeer`. Wait for `alloc.PreparePeer(ctx, peer)` to succeed for each peer address and port before calling `alloc.WriteTo(payload, peer)`. Writing to a valid but unprepared peer on a live allocation returns `turn.ErrNotPrepared`. If a prepared binding expires or fails, the write returns the cause. Writes use ChannelData exclusively and never fall back to Send indications.
6. Read relayed datagrams with `alloc.ReadFrom(p)`. It returns the payload length and the peer's canonical `netip.AddrPort` on success.
7. Before calling `alloc.Close()`, arrange to interrupt blocked socket I/O independently, for example with a write deadline. Otherwise a blocked write can prevent `Close` from returning. Call `alloc.Close()` to request release of the relay. When you finish with the socket, close it to unblock the receive loop and wait for the loop to exit.

An allocation can serve multiple peer IPs. The client [refreshes permissions](docs/adr/2026-12-21-permission-refresh.md) in sequential requests sized for the server path. Preparation can fail locally if one peer and the credentials exceed the request size limit. A final refresh error stops the pass and permanently fails writes to all prepared bindings with `turn.ErrPermissionRefreshFailed` and the cause, subject to existing readiness checks. The allocation stays open. More requests take more time, so allow for round trips and retries when choosing a refresh interval. There is no guaranteed peer count or completion time.

`client.Close()` aborts current transactions. Aborting a refresh can cause the allocation to close itself. You still own the socket and must call `alloc.Close()` to wait for allocation workers to finish. The library returns [typed errors](errors.go) without logging them. A match on `errors.Is(err, net.ErrClosed)` can mean the allocation closed, a transaction was aborted, or the underlying socket closed.

## Test fixture

The exported `turntest` package is a fork-owned, in-process scripted TURN responder covering exactly the request subset this client emits, with the knobs both this repository's and wiremux's integration tests need. It is a maintained verification aid with an example-level guarantee: it parses with `pion/stun` and `internal/proto`, hand-parses nothing, and claims no RFC conformance, relay quality, or interoperability. It must never be imported by non-test code.

## Development

See the [conventions guide](docs/conventions.md) for observed preferences and the ADRs that define required contracts.

Run the ordinary local gate with `task verify` and the complete exact-head certification with `task preflight`. See [CI configuration ownership](docs/ci-maintenance.md) for shared validation behavior, action-pin equality groups, and inherited configuration status.

Validation tool versions in `scripts/tool-versions.env` are owned by the repository maintainers. Review those pins weekly alongside the dependency-update queue and before every release, updating one tool family at a time. Tools invoked by `task check` must support the consumer-facing Go version in `go.mod` because required CI installs that version; validate affected pin changes by running `task check` under that Go version with `GOTOOLCHAIN=local`, then run `task preflight` under the validation Go pin. The validation Go pin may advance independently of the consumer-facing `go` directive; raising that directive remains an explicit release decision.

This manual policy covers Go, Task, golangci-lint, govulncheck, actionlint, and gitleaks. Retire it only when every pin has moved to an equivalently validated automated manifest.

## License

MIT. See [LICENSE](LICENSE).
