# Allocation expiry in turntest implementation plan

- **Date** 2026-12-12
- **Status** Complete ([#177](https://github.com/the-sarge/turn/issues/177))
- **Track** 4 of 4 in the [December architecture deepening program](2026-12-12-architecture-deepening-program.md)
- **Depends on** Nothing
- **Related** [Fork-owned fixture](2026-08-15-fork-owned-test-fixture.md), [prepared-only writes](2026-08-15-prepared-only-writes.md)
- **Normative scope** One change, its boundaries, invariants, acceptance evidence, blockers and stop conditions
- **Audit history** None at adoption. See the publication and implementation reviews for receipts.

## Goal

Prevent an expired relay from forwarding traffic or being renewed while cleanup is pending. Use one definition of a live Allocation in the test server. The deadline decides availability. The sweep reclaims resources.

## Current Shape (verified 2026-12-12)

`turntest/turntest.go:4-12,34-39,56-66,167-173,186-238,240-350` defines the example-level fixture, counts map entries, dispatches listener requests serially, and periodically removes expired entries. Each relay reader holds its own Allocation pointer. Peer forwarding checks permission and binding expiry without checking the Allocation's deadline or current identity.

`turntest/respond.go:117-160,194-217,219-275,328-341,384-429` uses map membership for duplicate detection, renewal, permission and binding updates and client forwarding. In a controlled expired-but-unswept example one entry still counted, forwarded a peer packet and accepted a renewal. That can extend a missed renewal for another full lifetime. The other paths follow from inspection. A nominal 20 ms sweep interval is no deadline guarantee.

`turntest/forward_test.go:34-141` already isolates permission and binding behavior. `turntest/turntest_test.go:113-276` exercises the server and `e2e_helpers_test.go:81-109` includes a short lifetime. There is no established downstream incident.

## Decision

Under `Server.mu` sample current time once for each decision, including a sweep pass, after acquiring the lock. A live Allocation is the current entry for this five-tuple with `now.Before(expiresAt)`. Equality is expired. When the caller holds an Allocation pointer, require identity with that entry. Use one private rule for lookup, counting, renewal, permission creation, binding, both relay directions and cleanup. Counting takes one snapshot without deleting or closing. Use the same sample for decisions and dependent timestamp updates. A ticker schedules cleanup and cannot supply a stale admission time.

Preserve existing authentication, transport, malformed input and configured rejection precedence. An otherwise valid duplicate Allocate receives 437 while live. When Allocate finds an expired predecessor, detach it under lock and close its relay outside the lock before creating its replacement. The listener serializes requests but runs independently of the sweeper (`turntest/turntest.go:139-141,252-270`). If sweep detached first, the key is free immediately. Sweep alone closes that relay after unlocking. A new relay may briefly coexist with that detached socket. Do not wait for sweep or transfer its close responsibility. The identity check rejects new forwarding through the detached reader from the moment of removal. Open a fresh socket with empty child maps. Recheck the closed gate and reserve the reader in the wait group under the lock at publication. Dispose of an unpublished socket if shutdown wins. Failed creation cannot restore expired state. No listener or relay I/O under the mutex.

Positive Refresh renews only a live Allocation. On expired or absent state use the existing missing-Allocation response for otherwise valid updates. Zero-lifetime Release still succeeds even when absent, detaching any current entry. Coordinate sweep, replacement, Release and server shutdown through map removal so the remover alone closes the detached relay. Retain joins. Reject new forwarding decisions after expiry or detachment, including decisions on a future-dated old reader. Previously admitted writes can finish or encounter a closed socket. Preserve child expiry comparisons and the direction-specific permission and channel checks, including Data indications for permitted peers without a live binding.

**Owner's design** Adopt a locked liveness decision on the server's existing map and deadline. A captured relay reader brings its identity to that decision. No extra per-relay timer, liveness flag or independently authoritative cache is needed.

**Rejected alternatives — do not do this**

- Sweeping faster or adding a timer per relay leaves a scheduling gap and adds coordination. Revisit — `none: rejected on merit`.
- Key-only lookup lets an old reader borrow a new Allocation. Overwriting an expired entry can orphan its socket. Revisit — `none: rejected on merit`.
- A public clock or additional fixture option expands the API for a local boundary case. Revisit only with an independent accepted fixture requirement for externally controlled time.

**Non-goals** No full-server conformance, replay or delayed-client-datagram tracking, generation on the wire, new lifetime default, new child permission policy, sweep cadence change, client change or public clock.

## Slice Graph

| Slice | Disposition | Delivers | Blocked by | Removes temporary seam |
| --- | --- | --- | --- | --- |
| T4.S1 | Complete | Enforce the Allocation deadline before fixture cleanup | None | None |

## Implementation Slices

### Slice T4.S1 — Enforce the Allocation deadline before fixture cleanup

**What it delivers** Apply deadline and identity checks through server operations, both relay paths, same-tuple replacement and resource cleanup. Exercise both controlled state and real relay shutdown.

**Existing-work disposition** New slice. Retain the fixture's live-permission enforcement and direction-specific behavior. Leave the earlier permission-expiry repair intact. Its subject was permission under a live Allocation, distinct from this parent lifetime.

**Blocked by** None. Fixture state and socket cleanup can be exercised by existing tests and direct requests. T3 and the two client changes supply no prerequisite.

**Single owner after merge** The server map under `mu` owns identity, deadline, detach and reader registration. The operation removing a socket owns closing it after unlock. Allocate closes its own predecessor before replacement and may publish during a sweep-owned close. The listener serializes creates, the server waits for its readers, and existing child records keep their own deadlines.

**Authority completeness** Trace creation, valid renewal, denial, forwarding, Release, sweep and shutdown through current membership. State is process-local. No persisted fact, migration or restart path changes.

**Transitional-seam budget** None. Replace presence-only admission in the same change. Keep physical membership for reclamation distinct from logical liveness. A sweep-owned socket awaiting disposal has no admission authority. This existing overlap requires no migration or extra coordination.

**Blast radius** Counting becomes a linear scan in a small fixture. Lookups stay local to the server lock and no new goroutine is required. Preserve shutdown versus publication, fresh child maps, authentication ordering, live duplicate errors and child behavior. Tests relying on an expired relay may now expose a real missed renewal. No public signature, wire format, dependency or schema change. No known untraced effect within these boundaries.

**Artifact classification** The exported test server, direct request tests and socket cleanup tests are verification aids. The fixture change is independently useful and creates no product prerequisite. Under the fixture ADR, this fork maintains `turntest` to keep TURN and wiremux integration tests independent of the upstream server. Keep its documented UDP subset and options. Retire it when both repositories certify against an external server in CI or an accepted replacement lands. Plans and tracking are process metadata. No maintained verification aid is approved to block shipped work.

**Representation contract** Example-level for the fixture's existing UDP request subset and in-memory `allocationState` objects. `Server` owns the five-tuple key on its single listener, pointer identity, Go deadlines and relay sockets. `pion/stun` and `internal/proto` retain framing, authentication primitives and TURN attribute decoding. No general interoperability guarantee. This domain, guarantee and the finite evidence below apply to each acceptance criterion.

**Contract closure** Not triggered for shipped work. This is a bounded correction to an example-level fixture. The direct checks below exercise distinct operations without imposing recursive closure or a new maintained harness.

**TDD and preservation evidence**

1. First set up an expired unswept entry with otherwise live children. Show the old count, forwarding and late renewal. Use controlled times at the private decision boundary for just before, equal and after the deadline. Cover mixed live and expired count without cleanup, timely extension, failed late extension, and the same missing-state result after sweep. No wall-clock sleeps to hit equality.
2. Exercise valid mutation and relay paths on live and expired entries. Check missing-state responses for positive Refresh, CreatePermission and ChannelBind, a successful absent Release, live duplicate 437, both directions and both permitted peer delivery forms. Retain the permission and binding tests. Check a detached yet future-dated reader after removal or replacement. An in-memory example isolates liveness but cannot establish socket cleanup.
3. With a real relay, exercise expired same-tuple replacement before cleanup. Observe one close of the old relay, a functioning fresh Allocation without old child state, and shutdown returning after reader exit. In the planned in-memory detached-reader example from step 2, use the existing `Server.expire` seam (`turntest/turntest.go:262-287`) to model sweep removing the entry and unlocking. Make a new entry current before the sweep owner closes the returned relay. This example needs no second real socket scenario. Check one closer and immediate rejection of the detached reader even before physical close. Retain publication refusal when server shutdown wins. A socket round trip alone cannot establish the exact deadline.

**Evidence budget** Use one representative per listed operation or distinct failure, sharing setup and existing assertions. One deadline table covers equality, without crossing it with each operation. One socket lifecycle scenario suffices. No added platform matrix. Stop after those cases and the validation gates pass. No extra mutation, timing, platform, repetition or hosted experiments. One initial review and at most one ordinary replacement under the shared protocol.

**Dispatch context budget** Read the two fixture source files, forwarding and server tests, plus the existing short-lifetime scenario. The only changed module is the server fixture. Its single map and listener keep the lifecycle and review bounded. Include only this contract, the referenced invariants and any intervening diff to those seams. No unresolved earlier review or second plan version is required.

**Slice decision audit — do not do this**

- Splitting request admission from forwarding or reclamation would let an expired Allocation remain usable or orphan a reader on replacement. Revisit — `none: rejected on merit`.
- Combining T3 would group verification aids with different owners and no common acceptance test. Revisit — `none: rejected on merit`.

**Stop conditions** Re-audit if a caller can still authorize use by presence alone, dispatch is no longer serialized or a relay can escape its join. Stop for a decision if the outcome needs replay detection, a public clock, a client change or a new child lifetime policy.

## Acceptance Criteria

- [x] The controlled live, equality and expired examples agree before and after sweep. Count is observational. Late positive Refresh cannot revive expired state.
- [x] Expired state cannot authorize permission or binding updates or either relay direction. Timely renewal, live duplicate 437, absent Release and live child behavior survive.
- [x] Same-tuple replacement starts clean and rejects a detached reader even with a future deadline. Allocate closes a predecessor it removes before replacement. A sweep-owned close can finish later. Only the remover closes the relay, once. Shutdown joins the readers and publication cannot escape the closed gate.
- [x] The change stays in the fixture and its tests with no new public option.

## Validation Gates

Run `go test ./turntest . -run 'Test(Allocation|SecondAllocate|ForwardFromPeer|ChannelBind|DenyPermissions|RejectChannelBind|DataIndication|Server|ClientE2E|ClientNonce)'` for focused feedback. Use `task preflight` for the full suite, race detection and repository checks. Hosted `ci.yml` runs `ci-required` on the same ready head.

## Operating Discipline

The shared review-loop and contract-closure protocols supplied by `$implement-architecture-slice` govern representation, artifact classification, bounded evidence and review, semantic families, and approach stops across review and verification. They also govern exact-head local certification, same-head hosted CI, diagnosis before reruns, merge, journal and pointer updates. No `Review-loop exception:` entries exist in `AGENTS.md`. Apply the shared design-cost reference to any scoped re-audit and use the [glossary](../../GLOSSARY.md).
