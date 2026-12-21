// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package turn

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/the-sarge/turn/v5/internal/client"
)

// Allocation is one live UDP relay allocation, returned by Client.Allocate.
// Peer addresses cross it as canonical netip.AddrPort values; inputs that
// cannot be canonicalized are rejected with ErrInvalidPeer. It delegates to
// the internal allocation, which remains the lifecycle owner.
type Allocation struct {
	conn        *client.UDPConn
	relayedAddr netip.AddrPort
}

func newAllocation(conn *client.UDPConn, relayedAddr netip.AddrPort) *Allocation {
	return &Allocation{conn: conn, relayedAddr: relayedAddr}
}

// RelayedAddr returns the canonical relayed transport address the server
// allocated, validated once at Allocate.
func (a *Allocation) RelayedAddr() netip.AddrPort {
	return a.relayedAddr
}

// PreparePeer creates a permission for peer on the allocation and waits until
// the TURN server confirms a channel binding for it. After it returns nil,
// writes to peer use ChannelData (or fail) for the lifetime of the
// allocation; they never fall back to Send indications. Concurrent calls for
// the same peer share one permission and one bind; canceling ctx wakes only
// that caller and leaves the shared work running. After unmapping, the
// peer must match the IP family of RelayedAddr. A mismatch fails locally
// before any permission or binding work.
func (a *Allocation) PreparePeer(ctx context.Context, peer netip.AddrPort) error {
	if ctx == nil {
		return errNilContext
	}

	canonical, ok := canonicalAddrPort(peer, canonicalUnmap)
	if !ok {
		return fmt.Errorf("%w: %s", ErrInvalidPeer, peer)
	}

	if canonical.Addr().Is4() != a.relayedAddr.Addr().Is4() {
		if err := a.conn.CheckPreparation(ctx); err != nil {
			return err
		}

		return errPeerFamilyMismatch
	}
	return a.conn.PreparePeer(ctx, canonical)
}

// ReadFrom waits for a relayed datagram or allocation closure. Returning
// a closure error can take longer if the initial release write blocks
// (see Allocation.Close).
// On success it copies the payload into p and returns the number of bytes
// copied and the canonical source peer.
//
// If p is too small, ReadFrom copies the prefix that fits but returns zero
// bytes, a zero netip.AddrPort, and io.ErrShortBuffer. The datagram is
// consumed and cannot be read again.
//
// Datagrams arriving while the receive queue is full are dropped, matching
// UDP semantics. Sealing leaves queued datagrams available to ReadFrom.
// Neither queued data nor closure has priority. When closure
// is selected, ReadFrom returns net.ErrClosed, wrapped with the terminal
// cause when the allocation sealed itself (for example
// ErrAllocationRefreshFailed).
func (a *Allocation) ReadFrom(p []byte) (int, netip.AddrPort, error) {
	return a.conn.ReadFrom(p)
}

// WriteTo writes payload to peer via the relay as ChannelData over the
// channel binding PreparePeer confirmed. Writes are prepared-only: a peer for
// which PreparePeer has not succeeded on this allocation returns
// ErrNotPrepared with zero network output; a prepared binding that has since
// expired or failed returns its cause (for example ErrChannelBindingExpired
// or ErrPermissionRefreshFailed) with zero network output. WriteTo never
// creates a permission, starts a binding, or sends a Send indication.
func (a *Allocation) WriteTo(payload []byte, peer netip.AddrPort) (int, error) {
	canonical, ok := canonicalAddrPort(peer, canonicalUnmap)
	if !ok {
		return 0, fmt.Errorf("%w: %s", ErrInvalidPeer, peer)
	}

	return a.conn.WriteTo(payload, canonical)
}

// Close seals the allocation. The first seal attempts to start one
// lifetime-zero Refresh transaction. The request may be retransmitted.
// Close does not wait for confirmation that the server released the relay.
// Sealing signals blocked ReadFrom calls. A read that selects closure
// waits for the initial release write to finish before returning the error.
// Queued data remains eligible as described on ReadFrom.
//
// Close waits for all allocation-owned goroutines to finish.
// It never closes or deadlines the caller-owned
// base socket: the caller must interrupt blocked socket I/O, including a
// WriteTo already in progress or I/O needed for Close to finish.
//
// If this call sealed the allocation, Close returns the error from starting
// the release transaction, or nil. A socket-close cause satisfies
// errors.Is(err, net.ErrClosed). If the allocation sealed itself, the first
// Close returns the recorded cause, including any error starting the release
// transaction. Later retransmission failures do not reach Close. Repeated
// calls still wait for workers to finish and return net.ErrClosed.
func (a *Allocation) Close() error {
	return a.conn.Close()
}
