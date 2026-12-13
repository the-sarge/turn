# Architecture deepening program — 2026-12-12

**Status** Complete. All four slices have landed.

## What this is

The two client changes address delayed work during shutdown and permission replacement during concurrent preparation. Two independent test changes protect what the suite can establish. Each linked plan owns its current contract, including the single numbered slice, evidence and stop conditions. GitHub and OmniFocus own live readiness and links. The [program tracker (#178)](https://github.com/the-sarge/turn/issues/178) lists each track and child.

## Outcomes that require no implementation

Keep [response authentication](2026-10-18-turn-response-authentication.md) and [registry ownership](2026-08-17-transaction-registry-plan.md). `internal/client/transaction.go:108-127,236-256` captures request facts and verifies before retirement. `internal/client/response.go:13-64` owns acceptance and visible attributes. No separate fifth track. Do not extract another verifier or fold policy into the registry. Either direction changes a useful boundary without demonstrated leverage. Revisit if a second real consumer appears, maintenance repeatedly duplicates policy edits, or a defect ties request capture to mistaken acceptance.

`internal/client/response_test.go:18-218` uses private registry details. When necessary to touch those tests, prefer bounded observable sends and outcomes where equally strong. Preserve evidence of continued retries after rejection, eventual valid completion, copied facts, one terminal winner and ID reuse. Do not migrate the suite wholesale. A policy-only test would lose registry evidence. Revisit if the internal coupling causes a concrete maintenance failure.

Retain [prepared-only writes](2026-08-15-prepared-only-writes.md), [permission ownership](2026-08-19-permission-owns-its-attempt.md), [caller-owned transport](2026-08-19-server-bound-transport-plan.md) and the [fixture's narrow scope](2026-08-15-fork-owned-test-fixture.md). Do not add a shared attempt framework, generic authenticated exchange, timing framework or public interface. Each adds obligations beyond the observed failures. Revisit only if a new accepted consumer or ownership change requires it. Keep packet optimization deferred pending profiles as in the [molding program](2026-08-14-turn-molding-program.md).

## Tracks, dependencies, and frontier

| Track | Plan | Parent issue | Slice | Blocked by | Size | Status |
| --- | --- | --- | --- | --- | --- | --- |
| T1 | [Allocation transaction admission](2026-12-12-allocation-transaction-admission-plan.md) | [#170](https://github.com/the-sarge/turn/issues/170) | [T1.S1 (#171)](https://github.com/the-sarge/turn/issues/171) | None | 1 PR | Complete |
| T2 | [Permission membership](2026-12-12-permission-membership-plan.md) | [#172](https://github.com/the-sarge/turn/issues/172) | [T2.S1 (#173)](https://github.com/the-sarge/turn/issues/173) | None | 1 PR | Complete |
| T3 | [Request observation](2026-12-12-request-observation-plan.md) | [#174](https://github.com/the-sarge/turn/issues/174) | [T3.S1 (#175)](https://github.com/the-sarge/turn/issues/175) | None | 1 PR | Complete |
| T4 | [Allocation expiry in turntest](2026-12-12-turntest-allocation-expiry-plan.md) | [#176](https://github.com/the-sarge/turn/issues/176) | [T4.S1 (#177)](https://github.com/the-sarge/turn/issues/177) | None | 1 PR | Complete |

There are no cross-track blocking edges. T2 must preserve the shutdown disposition in `internal/client/udp_conn.go`. Neither verification aid blocks a client change.

## Rules that bind every track

Use the [glossary](../../GLOSSARY.md). Preserve behavior outside each stated correction and keep one mutation owner per fact, with construction and consumption covered together. No temporary ownership split or new persisted authority is planned. These observations establish possible failures, without measuring production frequency.

The shared review-loop and contract-closure protocols supplied by `$implement-architecture-slice` govern execution. Use the exact plan slice and referenced invariants. Keep review receipts in review history and live pointers in the tracker. After review, certification and merge, record the dev-journal completion account and complete the corresponding task. Clear context between slices.
