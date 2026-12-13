# Allocation transaction admission implementation plan

- **Date** 2026-12-12
- **Status** Implemented ([#171](https://github.com/the-sarge/turn/issues/171))
- **Track** 1 of 4 in the [December architecture deepening program](2026-12-12-architecture-deepening-program.md)
- **Depends on** Nothing
- **Related** [Registry](2026-08-17-transaction-registry-plan.md), [lifecycle](2026-08-17-allocation-lifecycle-plan.md), [construction](2026-08-19-udpconn-construction-crossing-plan.md), [activation](2026-08-20-allocation-publication-activation-plan.md), [response authentication](2026-10-18-turn-response-authentication.md)
- **Normative scope** One change, its boundaries, invariants, acceptance evidence, blockers and stop conditions
- **Audit history** None at adoption. See the publication and implementation reviews for receipts.

## Goal

Stop a delayed worker from starting a new transaction after shutdown. Give the transaction registry enough information to order admission against the existing abort. Keep shutdown policy in `UDPConn`.

## Current Shape (verified 2026-12-12)

`internal/client/udp_conn.go:99-124,314-345,397-440,723-761` establishes the close signal and counts workers before their requests reach `performTransaction`. `internal/client/allocation.go:65-120,122-181` also sends periodic Refresh and CreatePermission through this path. `client.go:131-133,294-311,332-344` wires a shared registry, a separate send-only Release path and a private cancelable Allocate wait.

`internal/client/transaction.go:53-75,108-154,167-209,236-276` inserts under a mutex, sends outside it and aborts a snapshot. `internal/client/udp_conn.go:491-595` seals, aborts, notifies and emits Release before caller joins. A worker can pass its open check, pause, miss the snapshot and start a full retry schedule after Release. With a silent server and unblocked writes this produced seven CreatePermission sends and 7.8 simulated seconds of joining at the default retry interval. That demonstrates reachability, without estimating production frequency or imposing a deadline.

`close_latency_test.go:125-164` waits for the first datagram, so admission has already won. `internal/client/prepare_test.go:786-819` exercises a seal between retries. Neither controls the final gap. `allocation_test.go:204-221` checks the private callback shape to exclude destination authority.

## Decision

Bind a receive-only view of the Allocation's existing `closeCh` once at construction to the waited adapter. This supersedes only the one-argument waited callback shape at `docs/adr/2026-08-19-udpconn-construction-crossing-plan.md:31,127`. Preserve the separate waited and send-only operations. Pass the fact through the private callback to registry admission, keeping integrity and server destination with the root client. Adapt the callback test to check the message and receive-only signal types, preserving the raw-write and Start checks. Production Allocation waits cannot opt out. Keep initial Allocate on `PerformWithContext` and Release on `Start`, including unpublished cleanup.

With the registry mutex held, reject a sealed wait before insertion, send or timer. For an otherwise admissible request the open sample commits admission in the same critical section as live-ID insertion. Preserve integrity validation and duplicate-live-ID protection. A seal between sample and insertion cannot finish its abort until insertion is visible. A previously admitted entry must then be retired already or included in the snapshot. Keep identity checks on rollback, retry and rearm. No callback to the lifecycle owner, ordinary socket I/O or result wait under the registry lock. Keep the existing Release emission ordering under the close lock.

Distinguish an admission refusal and the registry's abort result from actual send errors, including a send error racing an abort. Do not classify an arbitrary `net.ErrClosed` from the socket as a refusal. After unlocking, an Allocation worker seeing refusal or registry abort with its seal observed uses `closedErr()`, which waits for the finalized cause. Preserve the joined Release failure on self-seal, caller Close's emission result and repeated Close semantics. Carry the shutdown disposition separately from wrapped errors so it cannot trigger a stale-nonce retry, permission eviction, binding failure, or another maintenance failure. A live `Client.Close` is still a snapshot abort with existing live failure handling. Preserve worker self-seal without self-join, caller joins, local waiter cancellation and the order abort → deallocation notification → one Release transaction. That transaction can retransmit.

**Owner's design** Adopt registry-owned admission. Only the registry can exclude the snapshot while admitting a transaction. Binding one immutable signal adds a construction obligation without duplicating the lifecycle. Only `UDPConn` closes it and interprets the cause.

**Rejected alternatives — do not do this**

- A second worker check leaves the same scheduling gap. Splitting reservation from sending adds a continuation callers must consume or roll back exactly once. Revisit either — `none: rejected on merit`.
- A registry group per Allocation adds lifetime bookkeeping and selective abort would change the disposition of an earlier Release. Revisit if multiple simultaneously live Allocations per client become supported.
- Enforcing physical silence would require controlling caller I/O or serializing shutdown behind writes. Revisit only if socket ownership changes.

**Non-goals** No socket interruption, new timeout, absolute close bound, data-plane change, response-policy redesign or change to readiness, retry schedules or the public API.

## Slice Graph

| Slice | Disposition | Delivers | Blocked by | Removes temporary seam |
| --- | --- | --- | --- | --- |
| T1.S1 | Complete | Refuse new waits when an Allocation seals | None | None |

## Implementation Slices

### Slice T1.S1 — Refuse new waits when an Allocation seals

**What it delivers** Carry the seal from construction through real waited registration and back to worker disposition. Update affected test adapters, authority assertions and lifecycle regressions together.

**Existing-work disposition** New slice. Retain the merged abort and activation behavior. The historical `prototype/prompt-interruption` branch uses a destination-scoped snapshot of an earlier transaction map. It cannot see a future insertion. Leave it retired and unmerged.

**Blocked by** None. The existing map already distinguishes a seal path from deletion. T2 can preserve that decision independently. No observer or fixture change is needed to gate a real registry.

**Single owner after merge** `UDPConn` owns seal, worker admission, join, terminal cause and failure policy. `TransactionRegistry` alone admits and retires IDs and schedules retries. The root client supplies send authority and integrity. The adapter only forwards facts.

**Authority completeness** The quiescent constructor installs the per-instance signal before activation. Follow it through permission, binding, both refresh paths and fresh attempts after 438. Release and initial Allocate have explicit separate entry points. No persisted fact, migration or restart path changes.

**Transitional-seam budget** None. Migrate the private adapter and its callers together. No second closed flag, group, callback into shutdown or temporary unguarded Allocation wait survives.

**Blast radius** One nonblocking sample per waited registration, off the data path. Keep global abort semantics, later reuse, cancellation, initial-send failure precedence, authentication before retirement, and server-only writes. Previously admitted writes can still finish after Release. A blocked caller socket can delay a join. No public signature, wire format, dependency or schema change. No known untraced effect within these boundaries.

**Artifact classification** The adapter and worker behavior are shipped. The admission guard and existing single terminal claim enforce lifecycle safety. Regression tests and controlled gates are verification aids. Plans and tracking are process metadata. No maintained verification aid is approved to block shipped work.

**Representation contract** Universal for valid internal Allocation waits using the bound channel and registry, including concurrent workers, timers and closure. The constructor owns signal identity and the locked registry owns live membership. STUN messages and copied request facts use existing builders and response policy. No claim over arbitrary traffic, generated ID uniqueness or blocked I/O duration. This domain, guarantee and the finite evidence below apply to each acceptance criterion.

**Contract closure** Triggered by lost shutdown and independently reachable worker, timer and retry schedules. One registry admission decision orders each waited transaction against seal. Rows describe coverage required by this plan, with no guard mutation needed.

| Semantic class | Disposition | Enforcement owner | Evidence | Status |
| --- | --- | --- | --- | --- |
| Seal wins before permission or binding registration | Refuse without entry, send or timer | Registry admission | Delayed worker and adapter checks | Covered |
| Periodic Refresh, permission refresh, binding maintenance or new attempt after 438 | Same admission, end quietly on sealed refusal | Registry admission, then UDPConn disposition | Delayed timer or retry and call-path inspection | Covered |
| Open sample wins, including blocked initial send or retry | Snapshot sees live entry or terminal winner, retired entry cannot rearm | Registry entry identity | Existing blocked-send and retry tests | Covered |
| Refused or aborted wait observes seal | Final cause for affected waiters, no failure side effects | UDPConn after registry unlock | Self-seal with emission error and retained membership | Covered |
| Live abort, genuine send failure, cancellation or verified completion | Preserve existing outcomes and single retirement | Registry claim and live caller policy | Abort, failure, response and cancellation tests | Covered |
| Release, unpublished cleanup, later Allocate and wait | Release once per seal, fresh signal on reuse, old wait remains refused | UDPConn construction and client wiring | Close order, cleanup and reuse | Covered |
| Interrupt an admitted socket write | Caller responsibility | Socket owner | Outside guarantee | Non-goal |

**TDD and preservation evidence**

1. First add a regression under `TestAllocationAdmission`. Gate the waited adapter immediately before the real registry in a controlled `testing/synctest` schedule. Pause CreatePermission, seal, observe Release, resume, and show the old late send. Require no send for that ID, no remaining wait or retry, the close result and a joined worker. A socket observer alone is too late. Release gates on failure.
2. Exercise the other schedule with the existing blocked-send and retry tests. Include one late timer or stale-nonce retry, self-seal with failed Release and a later Allocation sharing the registry. Check the completed attempt as well as the public waiter, which may wake early via `closeCh`. Inspect equivalent paths through the single adapter.
3. Keep `TestCloseInterruptsTransactionWaits`, registry ID reuse, forged-response and rollback cases, live Client abort, cancellation, activation, Release request shape and invalid-relayed-address cleanup. These guard established outcomes but cannot by themselves expose late admission.

**Evidence budget** One representative per row and distinct failure mode, reusing existing tests. Use controlled ordering and send identity instead of a wall-clock threshold for new evidence. Stop after those cases and the validation gates pass. No extra mutation, timing, platform, repetition or hosted experiments. One initial review and at most one ordinary replacement under the shared protocol.

**Dispatch context budget** Read the cited registration, close, retry and construction paths plus their focused tests. Review the method signature changes at the script boundaries only. One guard and one worker disposition across a fixed set of callers fit a single change. Include only this contract, the referenced invariants and any intervening diff to those seams. No unresolved earlier review or second plan version is required.

**Slice decision audit — do not do this**

- Splitting out adapter plumbing would permit an unguarded path or unused input and leave the regression unfixed. Revisit — `none: rejected on merit`.
- Merging T2 would simplify shared edits in `startPermissionAttempt` but would combine two independently observable failures, one reproducible without closure. Revisit — `none: rejected on merit`.

**Stop conditions** Re-audit if any waited path bypasses the common registration owner or cause lookup requires a lock cycle. Stop for a decision if resolution requires changing abort scope, Release ordering, response acceptance, socket authority, public contracts or adding an independent lifecycle.

## Acceptance Criteria

- [x] A sealed Allocation admits no new waited transaction. The delayed worker emits zero requests for that transaction and joins without waiting for its retry schedule.
- [x] Admission before seal retains single retirement and prevents rearm after abort. A genuine send failure retains its existing result.
- [x] Sealed refusal or abort reports the finalized close outcome without a new retry, eviction or maintenance failure. Self-seal, caller joins, waiter cancellation and Release order remain intact.
- [x] Initial Allocate and one Release transaction per seal remain separate. A later Allocation can work while an old delayed wait stays refused. The adapter grants no destination authority.

## Validation Gates

Run `go test . ./internal/client -run 'Test(AllocationAdmission|Close|ClientClose|TransactionRegistry|PreparePeer|Refresh|SelfSeal|ConcurrentCaller|UDPConn|Allocate|DeletedSurface|ZeroLifetime|FirstRefresh)'` for focused feedback. Use `task preflight` for the full suite, race detection and repository checks. Hosted `ci.yml` runs `ci-required` on the same ready head.

## Operating Discipline

The shared review-loop and contract-closure protocols supplied by `$implement-architecture-slice` govern representation, artifact classification, bounded evidence and review, semantic families, and approach stops across review and verification. They also govern exact-head local certification, same-head hosted CI, diagnosis before reruns, merge, journal and pointer updates. No `Review-loop exception:` entries exist in `AGENTS.md`. Apply the shared design-cost reference to any scoped re-audit and use the [glossary](../../GLOSSARY.md).
