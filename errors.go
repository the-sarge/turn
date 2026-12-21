// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package turn

import (
	"errors"
	"net"

	"github.com/the-sarge/turn/v5/internal/client"
)

// ErrClosed is net.ErrClosed. A matching error can report allocation closure,
// an aborted transaction, or a closed socket. Client.Close can abort a
// transaction while the allocation remains live.
var ErrClosed = net.ErrClosed

// ErrTransactionTimeout reports a STUN transaction whose retransmissions
// were all exhausted without an accepted server response. This includes
// transactions that received only responses rejected by method or integrity
// validation.
var ErrTransactionTimeout = client.ErrTransactionTimeout

// ErrAllocationRefreshFailed reports zero remaining lifetime or a refresh
// failure that seals the allocation. Examples include a socket write error,
// an unreadable lifetime, a timeout, a server rejection, or exhaustion of
// stale-nonce retries.
//
// If the initial lifetime is zero, Allocate returns no Allocation. On
// refresh failure, a live allocation seals itself and signals waiters.
// A blocked release write can delay their return (see Allocation.Close).
// PreparePeer, WriteTo, and ReadFrom report closure with an error wrapping
// both ErrClosed and the recorded cause. ReadFrom may still return queued
// data. The first Allocation.Close returns the cause. Later calls return
// ErrClosed.
var ErrAllocationRefreshFailed = client.ErrAllocationRefreshFailed

// ErrPermissionRefreshFailed reports a final error in any request of a
// permission refresh. It permanently fails writes for all prepared bindings
// subject to their existing readiness checks. The allocation stays live.
var ErrPermissionRefreshFailed = client.ErrPermissionRefreshFailed

// ErrChannelBindFailed reports a channel binding that could not be
// established or has failed for a prepared peer.
var ErrChannelBindFailed = client.ErrChannelBindFailed

// ErrChannelBindingExpired reports a confirmed channel binding whose
// server-side lifetime expired before the write.
var ErrChannelBindingExpired = client.ErrChannelBindingExpired

// ErrNotPrepared reports a WriteTo to a peer for which PreparePeer has not
// succeeded on this allocation. Nothing is sent: writes are ChannelData over
// a prepared binding or fail with zero network output.
var ErrNotPrepared = client.ErrNotPrepared

// ErrAlreadyAllocated means another Allocate call is in progress or the
// client still holds an allocation, which may already be closing. Wait for
// any pending Allocate call to finish. Close any live allocation and wait
// for Close to return before retrying.
var ErrAlreadyAllocated = errors.New("turn: already allocated")

// ErrInvalidPeer reports a peer address outside the canonical netip.AddrPort
// domain: it must be unicast, unmapped or mappable by unmapping, zone-free,
// and carry a nonzero port.
var ErrInvalidPeer = errors.New("turn: invalid peer address")

// ErrInvalidRelayedAddress reports that the server's Allocate success carried
// a relayed transport address that cannot be canonicalized. Allocate
// attempts a lifetime-zero Refresh before returning this error.
var ErrInvalidRelayedAddress = errors.New("turn: server reported an invalid relayed address")

var (
	errPeerFamilyMismatch = errors.New("turn: peer IP family differs from relayed address")
	errNilConn            = errors.New("turn: conn cannot not be nil")
	errInvalidServer      = errors.New(
		"turn: Server must be a canonical netip.AddrPort (unicast, unmapped, zone-free, nonzero port)")
	errInvalidPermissionRefreshInterval = errors.New(
		"turn: PermissionRefreshInterval must be zero or a positive duration less than 5 minutes")
	errNilContext                   = errors.New("turn: context must not be nil")
	errChannelBindNotFound          = errors.New("turn: no binding found for channel")
	errUnexpectedServerDatagram     = errors.New("turn: datagram from server is neither STUN nor ChannelData")
	errFailedToDecodeSTUN           = errors.New("turn: failed to decode STUN message")
	errUnexpectedSTUNRequestMessage = errors.New("turn: unexpected STUN request message")
)
