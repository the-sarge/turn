// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"net/netip"
	"slices"
)

type permissionBatch struct {
	addrs   []netip.AddrPort
	members []*permission
}

// Snapshot addresses give us only the traversal order. Select current
// permitted representatives under the membership lock. A pending peer relies on
// its own request, because one refused address rejects everyone in the batch.
// No permission is resolved here, and the lock never spans encoding or I/O.
func (m *permissionMap) selectBatch(order []netip.AddrPort, room int, confirmed map[*permission]bool) (permissionBatch, []netip.AddrPort) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	var batch permissionBatch
	for i, addr := range order {
		p := m.permMap[addr.Addr()]
		if p == nil || confirmed[p] || p.join() != nil {
			continue
		}
		room -= peerAttributeSize(p.addr.Addr())
		if room < 0 {
			return batch, order[i:]
		}
		batch.addrs = append(batch.addrs, p.addr)
		batch.members = append(batch.members, p)
	}

	return batch, nil
}

func (c *UDPConn) permissionOrder() []netip.AddrPort {
	order := c.permMap.addrs()
	// A missing cursor still defines the same cut in canonical IP order.
	after := c.refreshAfter
	slices.SortFunc(order, func(a, b netip.AddrPort) int {
		aFirst := a.Addr().Compare(after) > 0
		bFirst := b.Addr().Compare(after) > 0
		if aFirst != bFirst {
			if aFirst {
				return -1
			}

			return 1
		}

		return a.Addr().Compare(b.Addr())
	})

	return order
}

// A nonce challenge restarts selection, but a successful request still
// covers the same membership identities for this pass. A replacement at
// the same IP has a different identity and needs its own confirmation.
func (c *UDPConn) refreshPermissions() (sealed bool, err error) {
	order := c.permissionOrder()
	confirmed := make(map[*permission]bool, len(order))
	challenges := 0
	for len(order) > 0 {
		if c.isClosed() {
			return true, c.closedErr()
		}
		nonce := c.nonce()
		batch, rest := c.permMap.selectBatch(order, c.permissionRoom(nonce), confirmed)
		if len(batch.addrs) == 0 {
			if len(rest) != 0 {
				return false, errPermissionRequestSize
			}

			return false, nil
		}
		outcome, err := c.sendPermissions(nonce, batch.addrs)
		if outcome == permissionSealed {
			return true, err
		}
		if outcome == permissionChallenged {
			challenges++
			if challenges < maxRetryAttempts {
				order = c.permissionOrder()
				continue
			}
		}
		if err != nil {
			c.refreshAfter = batch.addrs[len(batch.addrs)-1].Addr()

			return false, err
		}
		for _, p := range batch.members {
			confirmed[p] = true
		}
		order = rest
	}

	return false, nil
}
