// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turntest

import (
	"net"
	"testing"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
)

// request dispatches a signed request synchronously, without a running sweeper.
func (c *peerDeliveryConn) request(t *testing.T, srv *Server, from net.Addr, method stun.Method, attrs ...stun.Setter) *stun.Message {
	t.Helper()

	setters := append([]stun.Setter{stun.TransactionID, stun.NewType(method, stun.ClassRequest)}, attrs...)
	setters = append(setters, stun.NewUsername(srv.opts.Username), stun.NewRealm(srv.opts.Realm), stun.NewNonce(srv.nonce), srv.integrity)
	msg, err := stun.Build(setters...)
	require.NoError(t, err)
	before := len(c.packets)
	srv.handleSTUN(msg.Raw, from)
	require.Len(t, c.packets, before+1)
	response := &stun.Message{Raw: c.packets[before]}
	require.NoError(t, response.Decode())
	require.Equal(t, msg.TransactionID, response.TransactionID)

	return response
}

func expiryFixture() (*Server, *allocationState, *peerDeliveryConn, *net.UDPAddr) {
	srv, alloc, conn, peer := peerDeliveryFixture()
	srv.opts = Options{Username: "user", Realm: "turntest.local", Password: "secret"}
	srv.integrity = stun.NewLongTermIntegrity(srv.opts.Username, srv.opts.Realm, srv.opts.Password)
	srv.nonce = newNonce()
	alloc.expiresAt = time.Now().Add(-time.Hour)

	return srv, alloc, conn, net.UDPAddrFromAddrPort(peer)
}

func TestAllocationExpiredBeforeSweep(t *testing.T) {
	srv, alloc, conn, peer := expiryFixture()
	srv.allocs["other"] = &allocationState{expiresAt: time.Now().Add(time.Hour)}
	assert.Equal(t, 1, srv.AllocationCount())
	require.Len(t, srv.allocs, 2)

	srv.forwardFromPeer(alloc, []byte("late"), peer)
	assert.Empty(t, conn.packets)

	deadline := alloc.expiresAt
	response := conn.request(t, srv, alloc.clientAddr, stun.MethodRefresh, proto.Lifetime{Duration: time.Minute})
	requireMismatch(t, response)
	assert.Equal(t, deadline, alloc.expiresAt)
}

func TestAllocationDeadline(t *testing.T) {
	for _, tc := range []struct {
		offset time.Duration
		live   bool
	}{
		{-time.Nanosecond, true},
		{0, false},
		{time.Nanosecond, false},
	} {
		t.Run(tc.offset.String(), func(t *testing.T) {
			srv, alloc, _, _ := peerDeliveryFixture()
			key := alloc.clientAddr.String()
			srv.mu.Lock()
			now := alloc.expiresAt.Add(tc.offset)
			before := srv.liveAllocationLocked(key, now)
			srv.expireLocked(now)
			after := srv.liveAllocationLocked(key, now)
			srv.mu.Unlock()
			require.Equal(t, tc.live, before == alloc)
			require.Equal(t, tc.live, after == alloc)
			require.Equal(t, tc.live, srv.allocs[key] == alloc)
		})
	}
}

func requireMismatch(t *testing.T, response *stun.Message) {
	t.Helper()
	require.Equal(t, stun.ClassErrorResponse, response.Type.Class)
	var attr stun.ErrorCodeAttribute
	require.NoError(t, attr.GetFrom(response))
	require.Equal(t, stun.CodeAllocMismatch, attr.Code)
}

func TestAllocationExpiredUpdates(t *testing.T) {
	srv, alloc, conn, peer := expiryFixture()
	addr := proto.PeerAddress{IP: peer.IP, Port: peer.Port}
	requireMismatch(t, conn.request(t, srv, alloc.clientAddr, stun.MethodCreatePermission, addr))
	requireMismatch(t, conn.request(t, srv, alloc.clientAddr, stun.MethodChannelBind, addr, proto.ChannelNumber(0x4001)))
}

func TestAllocationExpiredChannelData(t *testing.T) {
	srv, alloc, _, _ := expiryFixture()
	relay := &peerDeliveryConn{}
	alloc.relay = relay
	data := &proto.ChannelData{Number: 0x4000, Data: []byte("client")}
	data.Encode()
	srv.handleChannelData(data.Raw, alloc.clientAddr)
	require.Empty(t, relay.packets)
}

func TestAllocationRefreshWhileLive(t *testing.T) {
	srv, alloc, conn, _ := expiryFixture()
	deadline := time.Now().Add(time.Minute)
	alloc.expiresAt = deadline
	response := conn.request(t, srv, alloc.clientAddr, stun.MethodRefresh, proto.Lifetime{Duration: time.Minute})
	require.Equal(t, stun.ClassSuccessResponse, response.Type.Class)
	require.True(t, alloc.expiresAt.After(deadline))
}

type countedRelay struct {
	net.PacketConn
	closes      int
	readStopped chan struct{}
}

func (r *countedRelay) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := r.PacketConn.ReadFrom(p)
	if err != nil {
		close(r.readStopped)
	}

	return n, addr, err
}

func (r *countedRelay) Close() error {
	r.closes++
	if r.PacketConn == nil {
		return nil
	}

	return r.PacketConn.Close()
}

func TestAllocationDetachedBySweep(t *testing.T) {
	srv, alloc, conn, peer := expiryFixture()
	relay := &countedRelay{}
	alloc.relay = relay
	closers := srv.expire()
	require.Len(t, closers, 1)
	requireMismatch(t, conn.request(t, srv, alloc.clientAddr, stun.MethodRefresh, proto.Lifetime{Duration: time.Minute}))
	response := conn.request(t, srv, alloc.clientAddr, stun.MethodRefresh, proto.Lifetime{})
	require.Equal(t, stun.ClassSuccessResponse, response.Type.Class)

	// Model reuse while the sweep owner has yet to close the old socket.
	// A future deadline isolates identity from the expiry check.
	_, replacement, _, _ := peerDeliveryFixture()
	srv.allocs[alloc.clientAddr.String()] = replacement
	alloc.expiresAt = time.Now().Add(time.Hour)
	before := len(conn.packets)
	srv.forwardFromPeer(alloc, []byte("detached"), peer)
	require.Len(t, conn.packets, before)
	require.Zero(t, relay.closes)
	require.NoError(t, closers[0].Close())
	require.Equal(t, 1, relay.closes)
}

func (c *peerDeliveryConn) Close() error { return nil }

func TestAllocationReplacement(t *testing.T) {
	srv, old, conn, _ := expiryFixture()
	srv.done = make(chan struct{})
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	relay := &countedRelay{PacketConn: socket, readStopped: make(chan struct{})}
	old.relay = relay
	srv.wg.Add(1)
	go srv.relayLoop(old)
	t.Cleanup(func() { _ = srv.Close() })

	key := old.clientAddr.String()
	response := conn.request(t, srv, old.clientAddr, stun.MethodAllocate, proto.RequestedTransport{Protocol: proto.ProtoUDP})
	require.Equal(t, stun.ClassSuccessResponse, response.Type.Class)
	require.Equal(t, 1, relay.closes)
	fresh := srv.allocs[key]
	require.NotSame(t, old, fresh)
	require.Empty(t, fresh.permissions)
	require.Empty(t, fresh.bindings)

	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = peer.Close() })
	require.True(t, srv.bindChannel(key, 0x4000, peer.LocalAddr().(*net.UDPAddr).AddrPort()))
	data := &proto.ChannelData{Number: 0x4000, Data: []byte("fresh")}
	data.Encode()
	srv.handleChannelData(data.Raw, old.clientAddr)
	require.NoError(t, peer.SetReadDeadline(time.Now().Add(5*time.Second)))
	buf := make([]byte, 64)
	n, from, err := peer.ReadFrom(buf)
	require.NoError(t, err)
	require.Equal(t, data.Data, buf[:n])
	require.Equal(t, fresh.relay.LocalAddr(), from)

	require.NoError(t, srv.Close())
	select {
	case <-relay.readStopped:
	default:
		t.Fatal("shutdown returned before the old reader stopped")
	}
	require.Equal(t, 1, relay.closes)
	require.False(t, srv.storeAllocation(key, old))
	require.Empty(t, srv.allocs)
}
