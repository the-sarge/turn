# Permission membership implementation plan

- **Date** 2026-12-12
- **Status** Complete via [#173](https://github.com/the-sarge/turn/issues/173)
- **Track** 2 of 4 in the [December architecture deepening program](2026-12-12-architecture-deepening-program.md)
- **Depends on** Nothing
- **Related** [Permission ownership](2026-08-19-permission-owns-its-attempt.md), [readiness](2026-08-19-permission-readiness-plan.md), [binding readiness](2026-08-19-channel-binding-readiness-plan.md), [prepared-only writes](2026-08-15-prepared-only-writes.md)
- **Normative scope** One change, its boundaries, invariants, acceptance evidence, blockers and stop conditions
- **Audit history** None at adoption. See the publication and implementation reviews for receipts.

## Goal

Keep a successful replacement on the refresh list when an earlier attempt fails. Let the map select current membership and join the attempt in one operation. A caller needs no protocol for deciding whether a cached pointer can still be used.

## Current Shape (verified 2026-12-12)

`internal/client/udp_conn.go:224-253,257-343` looks up a permission, checks readiness and then joins or starts work. `internal/client/permission.go:30-115` lets a resolved failure start again on the same object. Removal uses only the IP. `internal/client/allocation.go:122-131` refreshes a snapshot of map members.

A caller can pause after lookup. Another caller fails and removes that entry. A third succeeds on its replacement. The first can then start work on the detached object. Success is outside refresh membership and failure can delete the replacement. A controlled failure left the next refresh with zero sends. This remains possible while the Allocation is open. A consumer that normally closes after failure reduces exposure but the library permits concurrent callers and a retry.

`internal/client/permission_test.go:69-105,143-156` exercises restart on the same object and performs removal in test setup. `internal/client/prepare_test.go:259-343,786-819` provides real attempt, retry and seal evidence. Reopen only the detached-entry exclusion at `docs/adr/2026-08-19-permission-readiness-plan.md:37`.

## Decision

Give `permissionMap` one operation keyed by canonical peer IP. While it owns membership, select or create the current permission and return ready, joined or elected to run the attempt. No independently restartable lookup result escapes. Preserve the representative address for refresh. A permission owns one initial attempt and its immutable result. A fresh attempt following final failure belongs to a fresh entry. If both locks are needed, acquire membership before permission state, with no reverse acquisition.

Release locks before worker registration, TURN I/O, cause lookup, waiting or cancellation. The elected caller arranges the existing tracked worker. `UDPConn` decides the failure disposition and requests removal only on final CreatePermission failure, including exhausted retries. Only the matching entry may be removed and that removal precedes publishing failure to its waiters. Existing joined readers keep their exact result even after replacement. A caller still waiting to select sees the current entry. Do not restart a completed entry or reinsert a detached one.

Keep intermediate stale-nonce responses within one attempt. Worker registration refusal or observed shutdown resolves with the terminal result and retains membership. Preserve existing distinctions between transaction failure and an observed seal, including T1's disposition if present. A canceled waiter leaves the shared worker alone. Keep the refresh snapshot inclusive of pending and permitted-but-unbound members. Permission refresh failure continues to terminalize prepared bindings without changing membership.

**Owner's design** Adopt selection under the map's existing ownership with the permission's own readiness operation. This removes a caller-held validity obligation. `UDPConn` still decides when to remove, as in the ownership ADR. The map alone changes membership.

**Rejected alternatives — do not do this**

- Conditional deletion alone leaves a detached success. Retrying on the old pointer or reinserting it gives two generations authority. Revisit — `none: rejected on merit`.
- Do not merge permission and channel-binding attempts. Their keys, rollback, expiry and failure transitions differ. Revisit only if permission acquires a separate expiry or eligibility policy and the ownership ADR is reopened.
- A lock across worker admission or network work couples peers and shutdown. Revisit — `none: rejected on merit`.

**Non-goals** Keep binding ownership, prepared-only writes, retry counts, timing, request shape, refresh failure policy and waiter cancellation. No per-permission expiry, transaction admission change or consumer change.

## Slice Graph

| Slice | Disposition | Delivers | Blocked by | Removes temporary seam |
| --- | --- | --- | --- | --- |
| T2.S1 | Complete | Join the current permission and keep its replacement refreshable | None | None |

## Implementation Slices

### Slice T2.S1 — Join the current permission and keep its replacement refreshable

**What it delivers** Migrate the preparation caller, permission lifecycle, removal operation and affected tests through a real failed attempt, successful replacement and observed permission refresh.

**Existing-work disposition** New slice. Retain the readiness ADR and the joined-result guarantee. Replace only assertions and setup that authorize detached restarts, use a mutating lookup as an observation or simulate deletion instead of testing its ordering.

**Blocked by** None. Membership can be fixed and tested on an open Allocation using the current scripted transaction seam. T1 handles a different decision and may touch the same worker. Reconcile that local diff when landing second.

**Single owner after merge** The map mutates membership and ensures selection stays current. Permission publishes readiness and the joined result. `UDPConn` owns retry, eviction policy, worker accounting and seal. Binding remains per transport address.

**Authority completeness** From canonical peer selection through attempt completion and the refresh snapshot, membership comes from the same map. Retired handles carry results only. No persisted fact, migration or restart path changes.

**Transitional-seam budget** None. Remove the split lookup/start and key-only removal paths in this change. Keep no parallel cache, generation counter or test-only production accessor.

**Blast radius** A short membership critical section replaces separate lookups. It must exclude blocking work. No extra round trip on the success path. Preserve per-IP authorization across ports, independent bindings, typed failures, goroutine joins, and the existing per-Allocation isolation. No public signature, wire format, dependency or schema change. No known untraced effect within these boundaries.

**Artifact classification** Membership and preparation are shipped behavior. Current-entry selection and retirement enforce concurrency safety. Scripted attempts and request inspection are verification aids. Plans and tracking are process metadata. No maintained verification aid is approved to block shipped work.

**Representation contract** Universal for canonical `netip.AddrPort` peers accepted by this Allocation. The client canonicalizes addresses, the map keys on `Addr()`, and the permission owns the typed attempt handle. The refresh check uses existing STUN and peer-address decoding. Network success is outside the guarantee. This domain, guarantee and the finite evidence below apply to each acceptance criterion.

**Contract closure** Triggered by lost refresh membership across independently scheduled selection, retirement and completion. A preparation can only join or start on the current member, and only its own failure may remove it. Coverage below uses no mutation.

| Semantic class | Disposition | Enforcement owner | Evidence | Status |
| --- | --- | --- | --- | --- |
| Missing, pending or permitted IP, including two ports | Elect once, join or reuse, keep bindings distinct | Map selection with permission readiness | Concurrent preparation and request counts | Covered |
| Caller delayed before election across retirement | No gap for a stale election, later selection uses the current member | Map selection and removal under one membership lock | Paused-lookup reproduction and production call-path inspection | Covered |
| Final failure and subsequent caller | Retire current identity before wake, select fresh member | Map removal requested by UDPConn | Real failure and immediate retry | Covered |
| Joined reader delayed across replacement | Original result, no ability to restart or evict the new member | Permission handle and map selection | Delayed read, repeat prepare and direct refresh | Covered |
| Intermediate 438, then success or exhaustion | Retain through retry, remove only on final failure | UDPConn worker | Stale nonce cases | Covered |
| Canceled waiter, failed registration or observed seal | Local cancellation or closed result, no eviction caused by shutdown | UDPConn | Waiter and close cases | Covered |
| Refresh snapshot and failure | Include pending and unbound members, fail prepared bindings on real failure | Map snapshot and UDPConn | Decoded CreatePermission and failure cases | Covered |

**TDD and preservation evidence**

1. First expose the old split using a controlled lookup paused across failure and replacement. Demonstrate the missing refresh or extra create. Keep the reproduction schedule in the change description when the split disappears. Inspect the resulting production paths from `awaitPermission` through each election and removal. Check the membership lock spans selection through join or election, matching-entry removal uses that same lock, and no production caller can elect work through a retained pointer. No permanent pause hook. Separately, retain a test through the resulting selection operation and a real worker. Delay reading the first failure until a new caller succeeds. That delay tests the joined result alone. Check original error, fresh identity, one runner and no extra CreatePermission when preparing again.
2. Observe the next explicit permission refresh in the script and decode the peer IP. Include pending and unbound membership. A successful ChannelBind also renews permission, so successful delivery cannot establish this fact. Use the actual failure path to check removal before wake. A map-only test cannot establish the worker's ordering.
3. Preserve the two-port case, independent bindings, stale-nonce success and exhaustion, waiter-local cancellation, seal, failed registration and binding loss on refresh failure. Adapt the old same-object tests without losing their joined-error assertion. Keep every gate releasable during cleanup.

**Evidence budget** Use one representative per class and materially different failure, combining the delayed reader, replacement, repeat and refresh in one scenario. Reuse preparation tests for established outcomes. Stop after those cases and the validation gates pass. No extra mutation, timing, platform, repetition or hosted experiments. One initial review and at most one ordinary replacement under the shared protocol.

**Dispatch context budget** Limit reading to the cited map, creation worker, preparation tests, refresh snapshot and related ADR. If T1 landed include only the changed failure disposition and adapter boundary. One per-IP lifecycle and its callers fit one context. Include only this contract, the referenced invariants and any intervening diff to those seams. No unresolved earlier review or second plan version is required.

**Slice decision audit — do not do this**

- Splitting conditional removal from selection would leave a successful detached attempt possible. Revisit — `none: rejected on merit`.
- Combining T1 would ease overlapping worker edits but couple an open-Allocation race to unrelated registry ordering. Revisit — `none: rejected on merit`.

**Stop conditions** Re-audit if a removed entry can still elect work or the lock order requires a blocking call. Stop for a decision if closing the race requires changing binding authority, retry or refresh policy, public cancellation semantics or the accepted shutdown contract.

## Acceptance Criteria

- [x] Production call-path inspection shows current membership selection and joining or electing an attempt are indivisible under the same lock as identity-checked removal. A removed permission cannot start another attempt or remove its replacement.
- [x] Final failure retires only the matching entry before wake. A delayed joined reader sees its original result after a successful replacement.
- [x] Repeat preparation reuses the successful permission. A directly observed refresh includes its IP and retains pending and unbound membership.
- [x] Port sharing, separate bindings, intermediate 438 handling, cancellation, observed seal, worker joins and refresh failure disposition remain intact.

## Validation Gates

Run `go test ./internal/client -run 'Test(Permission|Prepare|CreatePermissions|WriteToPreparedOnly|UDPConn|BindingReadiness)'` for focused feedback. Use `task preflight` for the full suite, race detection and repository checks. Hosted `ci.yml` runs `ci-required` on the same ready head.

## Operating Discipline

The shared review-loop and contract-closure protocols supplied by `$implement-architecture-slice` govern representation, artifact classification, bounded evidence and review, semantic families, and approach stops across review and verification. They also govern exact-head local certification, same-head hosted CI, diagnosis before reruns, merge, journal and pointer updates. No `Review-loop exception:` entries exist in `AGENTS.md`. Apply the shared design-cost reference to any scoped re-audit and use the [glossary](../../GLOSSARY.md).
