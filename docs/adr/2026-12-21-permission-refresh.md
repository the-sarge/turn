# Refresh TURN permissions in bounded requests

Accepted on 2026-12-21 for A3. Amended on 2026-12-24 for [#193](https://github.com/the-sarge/turn/issues/193) to exclude pending permissions. This extends [permission membership](2026-12-12-permission-membership-plan.md) and preserves [transaction admission](2026-12-12-allocation-transaction-admission-plan.md) and [prepared-only writes](2026-08-15-prepared-only-writes.md).

## Why

A single CreatePermission request for every IP in an Allocation grows with membership. It can exceed a conservative UDP datagram size and eventually the STUN length field. Multiple peers remain supported without a fixed capacity guarantee. The number of addresses that fit depends on both address families and on the authenticated request.

## Admission and representation

After canonicalization and the existing cancellation and closure checks, PreparePeer rejects peers outside the allocated relay's address family before creating or joining a permission. This client has one relay per Allocation. A mismatched address can cause the server to reject an entire request under [RFC 8656 section 10.2](https://www.rfc-editor.org/rfc/rfc8656.html#section-10.2). WriteTo keeps its existing validation and readiness policy.

The client derives an exclusive STUN size limit from the server's address family. Following [RFC 8489 section 6.1](https://www.rfc-editor.org/rfc/rfc8489.html#section-6.1), assume ordinary IP and UDP headers, unknown path MTU and no known smaller IPv4 first hop. Stay below 548 bytes for IPv4 and 1,232 bytes for IPv6. The relay family determines each XOR-PEER-ADDRESS cost of 12 or 24 bytes. Include the STUN header, padded username, realm and nonce attributes, integrity and fingerprint. Size and encode with the same nonce, then check the encoded length before sending. A single address that cannot fit fails locally for either preparation or refresh. Other TURN methods keep their existing sizing.

## One pass

The existing permission timer visits canonical IPs in ascending order, wrapping around from the previous failed group's last IP. Before each request the permission map selects the current representatives for unsent keys under its read lock. Include permitted members, whether or not they have a channel binding. Skip departures and use the current representative for replacements. Release the lock before encoding or waiting. Selection does not resolve a pending attempt or withdraw work already selected.

Skip pending members. A server that refuses one address rejects the whole request, so a refused pending peer would fail every prepared binding. A pending peer loses nothing because its own request installs a full permission if the server accepts it. This replaces the rule in the permission membership plan that a refresh includes pending members.

Send one group at a time through the existing transaction registry. A successful pass covers all eligible members of its snapshot. An authenticated stale-nonce response takes a fresh snapshot and recalculates sizes. Skip only membership identities already confirmed in this pass. The third challenge ends the pass even if other requests succeeded between challenges. Ordinary retransmissions retain the original bytes. Peers permitted too late for selection in a pass rely on their own request until the next pass.

Stop at the first final failure. When a group fails, remember its last IP in traversal order. The next scheduled pass starts strictly after that IP, wrapping as necessary. Keep that starting point through successful passes. A seal ends work quietly. An error before a group can fit leaves the starting point unchanged.

## Consequences

A final failure on a live Allocation preserves the underlying cause and fails every prepared binding under the existing readiness ordering, including those in successful and unsent groups. This includes a refusal of one previously permitted peer. Membership and the Allocation survive. A later successful refresh cannot revive a terminal binding. Unsent permissions may expire, including permissions for unbound peers that can receive data.

If all members fit with the current credentials, a pass without retries needs only one request. Each additional group adds a round trip and potentially retransmissions. The timer waits its configured interval after completion. Rotation limits repeated obstruction by one failing group but guarantees neither fairness under churn nor completion before server expiry. There is no new timer, capacity policy, path discovery or public API.
