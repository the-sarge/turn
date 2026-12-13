# Request observation implementation plan

- **Date** 2026-12-12
- **Status** Implemented in [T3.S1 (#175)](https://github.com/the-sarge/turn/issues/175)
- **Track** 3 of 4 in the [December architecture deepening program](2026-12-12-architecture-deepening-program.md)
- **Depends on** Nothing
- **Related** [Server-bound transport](2026-08-19-server-bound-transport-plan.md), [Allocate exchange](2026-08-19-allocate-exchange-plan.md), [activation](2026-08-20-allocation-publication-activation-plan.md), [response authentication](2026-10-18-turn-response-authentication.md)
- **Normative scope** One change, its boundaries, invariants, acceptance evidence, blockers and stop conditions
- **Audit history** None at adoption. See the publication and implementation reviews for receipts.

## Goal

Keep retransmissions from hiding which request a test actually checked. Let a test name the next distinct TURN request in a scripted exchange and use that one recording for bytes and destination.

## Current Shape (verified 2026-12-12)

`observer_helpers_test.go:28-90,128-137,178-215,232-264` counts writes at entry, gates selected writes, then records copied bytes and a destination in parallel arrays. The client may retry after 25 ms. The two helpers exclude one ID or search for Refresh. Neither establishes the complete request order.

`allocate_ctx_test.go:308-338` finds authenticated bytes by ID but checks destination index 1. In a controlled delayed challenge the authenticated request was write three and write two repeated the anonymous request. This demonstrates a misleading assertion, with no evidence of misdirected production traffic. `allocate_ctx_test.go:69-81,288-305` starts a later exchange at a physical ordinal even though a prior Release can retransmit. `response_authentication_test.go:60-96,125-150` uses ordinals across preparation and refresh.

`observer_conn_test.go:18-110` tests recording completion and copy ownership. `allocation_zero_lifetime_characterization_test.go:66-113,212-223,258-277,327-346` counts distinct IDs across the recording, which catches extra Releases a local selection could miss.

## Decision

Keep an append-only observer recording. One entry owns a copy of the bytes and the destination value taken at the same write, made visible together under the existing mutex. Return independent bytes to readers. Preserve write admission, blocking gates, physical ordinals and completed count as distinct observations.

Walk completed records in recording order for a scripted exchange. Track the position and previously accepted requests for that scenario across steps. Decode with `pion/stun`. Only a repeat of a known ID with identical bytes and destination can be skipped. Match the next new request against the expected class, method and step, including meaningful attributes when methods repeat. Fail visibly on malformed data, changed bytes or destination for a known ID, wrong class, wrong method or an unexpected new request. Distinguish waiting for a missing record from observing an invalid one. Report test failures on the test goroutine.

Carry the same history from anonymous to authenticated Allocate, through CreatePermission and ChannelBind, and across Refresh and Release where used. In a later Allocate explicitly consume the first Release and recognize its repeats on either side of the later challenge. Keep the original scenario assertions and compare destinations on the entries that supplied the bytes. Keep whole-recording ID and malformed checks separate. At the existing completion checkpoint for the scripted exchange, snapshot the completed count once. Inspect unread entries through that count using the same reader. Accept only unchanged known retries, report malformed or unexpected records, then finish without waiting for future writes. For example, take the preparation snapshot when `PreparePeer` returns, before deferred cleanup. Where another scripted phase follows directly, continue the same reader across the transition and take the final snapshot at the end of the combined script. This keeps an expected early Refresh or Release in its own step. In `TestRefreshRejectsForgedResponses` (`response_authentication_test.go:147-157`), the last outbound checkpoint is after checking the second Refresh's lifetime and nonce and before sending its valid response. Inspect the suffix through that snapshot, then deliver the response as before. Acknowledgment lets the synchronous handler return and the next periodic interval begin (`internal/client/periodic_timer.go:46-59`). A subsequent scheduled request lies outside this observation. A canceled scenario must account for its observed prefix before continuing. Never discard an unexamined prefix by taking a new count after an action has started.

**Owner's design** Adopt direct ownership of complete write records in `observerConn` and a small test-side ordered reader per scenario. Keep scenario expectations at the call site. This removes the second lookup that could silently refer to another write.

**Rejected alternatives — do not do this**

- Searching ahead for a desired method or ignoring every known ID hides distinct intervening work or a changed retransmission. Revisit — `none: rejected on merit`.
- Longer timeouts do not couple an assertion to its bytes. A general responder would duplicate scripting and request policy. Revisit the responder only if additional test consumers need the same dialogue. Revisit longer timeouts as a fix — `none: rejected on merit`.
- Replacing physical counts throughout loses evidence about blocked writes and cancellation. Revisit — `none: rejected on merit`.

**Non-goals** No production change, retry change, timing framework, generic protocol parser, live transaction observer, new responder, or claim about ID reuse outside these bounded scenarios.

## Slice Graph

| Slice | Disposition | Delivers | Blocked by | Removes temporary seam |
| --- | --- | --- | --- | --- |
| T3.S1 | Complete | Match each TURN request to its own recorded destination | None | None |

## Implementation Slices

### Slice T3.S1 — Match each TURN request to its own recorded destination

**What it delivers** Replace fragile logical selection at the root observer and its affected Allocate, authentication and lifecycle callers. Preserve precise byte, address, nonce, lifetime and physical-write checks in the same change.

**Existing-work disposition** New slice. Retain recording completion, immutable snapshots and distinct-ID assertions. Replace the ordinal and filtering assumptions only where they select a logical request.

**Blocked by** None. Scripted recordings and existing client entry points suffice. A write observer cannot demonstrate the pre-registration gap in T1. The fixture in T4 uses a separate server.

**Single owner after merge** `observerConn` appends and snapshots records. A scenario reader owns its consumed position and known identities. The test specifies the expected dialogue. Raw admission remains at write entry.

**Authority completeness** Only test recording and comparison change. The existing decoder and scenario assertions handle message meaning. No persisted fact, migration or restart path changes.

**Transitional-seam budget** None. Migrate logical consumers together. Keep raw access backed by the same record storage, with no parallel arrays or second logical filter.

**Blast radius** Small scenario-local history and copied test bytes. Recording order can differ from blocked write admission. Preserve race-safe reads, gate cleanup, finite waits, forbidden-response checks and zero-send evidence. No change to client behavior or response authentication. No public signature, wire format, dependency or schema change. No known untraced effect within these boundaries.

**Artifact classification** The observer, test scripts and regression cases are verification aids only. This independent test change has no blocking edge to shipped behavior. Plans and tracking are process metadata. No maintained verification aid is approved to block shipped work.

**Representation contract** Example-level for recorded, scripted STUN request sequences with distinct new transaction IDs and byte-identical retries. `observerConn` owns recorded bytes and destination strings. `pion/stun` and existing TURN attribute decoders own the message representation. No inference about arbitrary wire inputs or unrelated concurrent streams. This domain, guarantee and the finite evidence below apply to each acceptance criterion.

**Contract closure** Not triggered. The defect affects selected test evidence. It creates no runtime owner or shipped guarantee. Focused scenarios distinguish the observed failures without recursive closure of the observer.

**TDD and preservation evidence**

1. First force the anonymous retry before the challenge using a controlled trace or gate. Make the authenticated destination deliberately different in a test recording. Verify that the destination check detects the third write's mismatch even when the second destination is correct. Keep a passing identical-retry example. Use a comparison result observable without leaving an intentionally failing test.
2. Exercise an interleaved prior Release retry during later Allocate, and permission retransmission before ChannelBind. Include an unexpected distinct request before the expected one, malformed data, wrong class and changed same-ID bytes or destination in a small table. Include the final boundary in the table. After the last ChannelBind, an identical retry recorded by the result checkpoint passes. A distinct CreatePermission recorded alongside it must surface even though no next step is requested. Recording completes at the observer's append. Exclude writes blocked before that append. Keep the appended Refresh visible while `refreshGateConn` blocks the outer write so the test can inject its response before releasing the wrapper (`allocation_zero_lifetime_characterization_test.go:141-154,322-334`). Synthetic cases isolate identity, while the real client scenarios verify the reader is actually used.
3. Keep `TestAwaitWriteWaitsForRecording` and the gated logical reader case in `TestObserverRequestFiltersWaitForRecording` or its direct replacement. Preserve byte-for-byte requests, forged-response rejection, nonce and lifetime checks, whole-trace distinct Release IDs, blocked retransmit and cancellation counts. Raw counts alone cannot identify the next request.

**Evidence budget** One passing trace per distinct ordering and one negative per named failure mode. Reuse the gated and whole-recording tests. Do not add a timing sweep or a general harness. Stop after those cases and the validation gates pass. No extra mutation, timing, platform, repetition or hosted experiments. One initial review and at most one ordinary replacement under the shared protocol.

**Dispatch context budget** Read the root observer helpers and their tests, and the cited logical selections in three root test files. One test-only reader, its call sites and unchanged raw semantics fit a single context. Include only this contract, the referenced invariants and any intervening diff to those seams. No unresolved earlier review or second plan version is required.

**Slice decision audit — do not do this**

- Splitting off a destination-only correction leaves the same selection bug in the next exchange. A storage-only precursor would duplicate access paths without independently resolving the assertion. Revisit — `none: rejected on merit`.
- Combining T4 would group test work but tie recording order to an independent server lifetime. Revisit — `none: rejected on merit`.

**Stop conditions** Re-audit if a scenario cannot distinguish known retransmissions from new work with its own history. Stop for a decision if preserving the evidence requires changing client timing, adding production hooks, defining a larger wire domain or building a general responder.

## Acceptance Criteria

- [x] The authenticated Allocate assertion uses the destination of the record that supplied its bytes, including after an anonymous retry.
- [x] The scripted exchanges select in recorded order, skip only unchanged known repeats and expose malformed or unexpected records. The final check includes the unread suffix through the existing completion snapshot without waiting for later traffic. A prior Release retry cannot stand in for either stage of a later Allocate.
- [x] Recording completion, independent byte copies, raw admission and write counts, gate behavior, request bytes, nonce, lifetime and full-trace distinct Release evidence survive.
- [x] The change stays in root tests.

## Validation Gates

Run `go test . -run 'Test(Observer|AwaitWrite|Allocate|SendAllocate|PreparePeerRejects|RefreshRejects|ZeroLifetime|FirstRefresh|ClientClose)'` for focused feedback. Use `task preflight` for the full suite, race detection and repository checks. Hosted `ci.yml` runs `ci-required` on the same ready head.

## Operating Discipline

The shared review-loop and contract-closure protocols supplied by `$implement-architecture-slice` govern representation, artifact classification, bounded evidence and review, semantic families, and approach stops across review and verification. They also govern exact-head local certification, same-head hosted CI, diagnosis before reruns, merge, journal and pointer updates. No `Review-loop exception:` entries exist in `AGENTS.md`. Apply the shared design-cost reference to any scoped re-audit and use the [glossary](../../GLOSSARY.md).
