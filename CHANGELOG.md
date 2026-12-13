# Changelog

## v5.3.3 — 2026-12-13

The UDP client refuses new transaction waits once an allocation starts closing. Concurrent peer preparation now joins the current permission and keeps replacement permissions eligible for refresh.

The `turntest` fixture enforces allocation expiry even when cleanup runs late. Scripted client tests now check each request against its own destination. The unused internal STUN stream adapter was removed.

The public Go API and Go 1.27 minimum are unchanged. The selected toolchain is Go 1.27.5. The module updates the indirect Pion DTLS dependency to v3.1.16 and adds Pion transport v5.0.0 alongside v4.

This source-only Go module release runs tests on Darwin/arm64 and Linux/amd64. Darwin/amd64 and Windows/amd64 are cross-build targets only.

## v5.3.2 — 2026-12-01

The UDP client now verifies the TURN response method and MESSAGE-INTEGRITY before completing an authenticated Allocate, Refresh, CreatePermission, or ChannelBind transaction. Invalid replies leave the transaction open for a genuine response. The client uses only attributes covered by the signature. The `turntest` responder signs responses to requests it can authenticate.

**Server compatibility.** The initial Allocate challenge can still be an unsigned 401 with a realm and nonce. After that challenge, servers must sign success and error responses to authenticated requests, including stale-nonce (438) errors. A 438 must include the request’s unchanged REALM and a nonempty NONCE before MESSAGE-INTEGRITY. Unsigned or unverifiable replies can exhaust retries and surface as `ErrTransactionTimeout`. A wrong password can produce that timeout even when the server signs its 401, because the client cannot verify the signature with the wrong key. See the [response authentication decision](docs/adr/2026-10-18-turn-response-authentication.md).

The public Go API and Go 1.27 minimum are unchanged. The selected toolchain is Go 1.27.4. The module updates `golang.org/x/crypto` to v0.58.0 and `golang.org/x/sys` to v0.49.0.

This is a source-only Go module release. Release validation runs tests on Darwin/arm64 and Linux/amd64 and cross-builds for Darwin/amd64 and Windows/amd64.

## v5.3.1 — 2026-09-15

Maintenance release following `v5.3.0-gs.1`, and the first owned-library release with a plain semver tag under the [versioning decision](docs/adr/2026-08-20-plain-semver-tags.md).

### Fixes and maintenance

- Require a live permission before `turntest` delivers peer datagrams, including when a channel binding is still live. Consumer tests that relied on delivery after permission expiry must renew permission or expect the packet to be dropped.
- Update dependencies and the validation toolchain to Go 1.27.1. The consumer Go floor remains 1.27.
- Strengthen test synchronization, bounded delivery, cleanup ownership, and protocol assertions; expose shared test helpers and named scenarios.
- Clarify existing socket ownership, allocation closure, queued-read, and client transaction-abort behavior in API comments.
- Consolidate CI range handling and validation policy ownership.

### Compatibility and platforms

No public API additions or removals, and no direct production TURN-client logic changes. Dependency updates are included. This remains an owned UDP TURN client library under `github.com/the-sarge/turn/v5`; the plain tag does not restore upstream Pion API compatibility. `turntest` remains a test-only fixture with an example-level guarantee.

Source-only release; no binary artifacts. Release validation exercises Linux/amd64 in GitHub Actions and Darwin/arm64 locally. Darwin/amd64 and Windows/amd64 are cross-build-only targets, without runtime validation in the release gate.

Earlier versions are recorded in the [development journal](docs/DEV-JOURNAL.md).
