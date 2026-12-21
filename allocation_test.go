// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/client"
	"github.com/the-sarge/turn/v5/internal/proto"
)

// invalidPeers is the rejection table for the canonical netip.AddrPort peer
// domain: every entry must fail PreparePeer and WriteTo with ErrInvalidPeer.
//
//nolint:goconst // Subtest labels; constants would break the table's literal names.
func invalidPeers() map[string]netip.AddrPort {
	return map[string]netip.AddrPort{
		"zero value":       {},
		"zero port":        netip.MustParseAddrPort("192.0.2.5:0"),
		"unspecified":      netip.MustParseAddrPort("0.0.0.0:2000"),
		"multicast":        netip.MustParseAddrPort("224.0.0.1:2000"),
		"zoned link-local": netip.MustParseAddrPort("[fe80::1%en0]:2000"),
	}
}

func TestAllocationPreparePeerRejectsNilContextFirst(t *testing.T) {
	script := &scriptedAllocationScript{}
	allocation, _ := newScriptedAllocation(t, script)

	//nolint:staticcheck // Nil is the programmer-error input under test.
	err := allocation.PreparePeer(nil, netip.AddrPort{})

	require.ErrorIs(t, err, errNilContext)
	require.NotErrorIs(t, err, ErrInvalidPeer)
	assert.Equal(t, int32(0), script.permissionCount.Load())
	assert.Equal(t, int32(0), script.bindingCount.Load())
}

func TestAllocateRejectsNilContext(t *testing.T) {
	allocation, err := (&Client{}).Allocate(nil) //nolint:staticcheck // Nil is the programmer-error input under test.

	assert.Nil(t, allocation)
	assert.ErrorIs(t, err, errNilContext)
}

func TestAllocationRejectsInvalidPeers(t *testing.T) {
	script := &scriptedAllocationScript{}
	allocation, _ := newScriptedAllocation(t, script)

	for name, peer := range invalidPeers() {
		t.Run("PreparePeer "+name, func(t *testing.T) {
			assert.ErrorIs(t, allocation.PreparePeer(context.Background(), peer), ErrInvalidPeer)
		})
		t.Run("WriteTo "+name, func(t *testing.T) {
			_, err := allocation.WriteTo([]byte("data"), peer)
			assert.ErrorIs(t, err, ErrInvalidPeer)
		})
	}

	assert.Equal(t, int32(0), script.permissionCount.Load(), "rejected peers must not reach the permission machinery")
	assert.Equal(t, int32(0), script.bindingCount.Load(), "rejected peers must not reach the binding machinery")
}

// TestAllocationPeerAliasCanonicalizes is the positive anchor: an IPv4-mapped
// IPv6 spelling of a peer canonicalizes onto the same permission and channel
// binding as the IPv4 literal, so writes after PreparePeer are ChannelData.
func TestAllocationPeerAliasCanonicalizes(t *testing.T) {
	script := &scriptedAllocationScript{}
	allocation, _ := newScriptedAllocation(t, script)

	mapped := netip.AddrPortFrom(
		netip.AddrFrom16([16]byte{10: 0xff, 11: 0xff, 12: 127, 13: 0, 14: 0, 15: 1}), 1234)
	require.True(t, mapped.Addr().Is4In6(), "test input must be the mapped spelling")

	require.NoError(t, allocation.PreparePeer(context.Background(), mapped))
	assert.Equal(t, int32(1), script.permissionCount.Load())
	assert.Equal(t, int32(1), script.bindingCount.Load())

	n, err := allocation.WriteTo([]byte("hello"), netip.MustParseAddrPort("127.0.0.1:1234"))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.True(t, proto.IsChannelData(script.lastWrite()),
		"write to the unmapped spelling of a prepared mapped peer must be ChannelData")
	assert.Equal(t, int32(1), script.bindingCount.Load(), "alias must not create a second binding")

	assert.Equal(t, netip.MustParseAddrPort("127.0.0.1:54321"), allocation.RelayedAddr())
}

// scriptInvalidRelayedServer answers Allocate requests on serverSock with a
// 401 challenge and then a success carrying an uncanonicalizable relayed
// address. Only the first Refresh matters. Its one buffered send can
// complete even if the caller has already left the test.
func scriptInvalidRelayedServer(serverSock net.PacketConn, firstRefresh chan<- []byte) error {
	buf := make([]byte, 1500)
	for {
		n, from, readErr := serverSock.ReadFrom(buf)
		if readErr != nil {
			return fmt.Errorf("read client request: %w", readErr)
		}
		msg := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
		if decodeErr := msg.Decode(); decodeErr != nil {
			continue
		}
		switch msg.Type.Method {
		case stun.MethodAllocate:
			var res *stun.Message
			if msg.Contains(stun.AttrMessageIntegrity) {
				res = stun.MustBuild(
					stun.NewTransactionIDSetter(msg.TransactionID),
					stun.NewType(stun.MethodAllocate, stun.ClassSuccessResponse),
					proto.RelayedAddress{IP: net.IPv4zero, Port: 0},
					proto.Lifetime{Duration: 10 * time.Minute},
					stun.NewLongTermIntegrity(testUsername, "pion.ly", testPassword),
				)
			} else {
				res = stun.MustBuild(
					stun.NewTransactionIDSetter(msg.TransactionID),
					stun.NewType(stun.MethodAllocate, stun.ClassErrorResponse),
					stun.ErrorCodeAttribute{Code: stun.CodeUnauthorized, Reason: []byte("Unauthorized")},
					stun.NewNonce("server-nonce"),
					stun.NewRealm("pion.ly"),
				)
			}
			if _, err := serverSock.WriteTo(res.Raw, from); err != nil {
				return fmt.Errorf("write Allocate response: %w", err)
			}
		case stun.MethodRefresh:
			firstRefresh <- msg.Raw

			return nil
		default: // The scripted exchange sends nothing else.
		}
	}
}

// TestAllocateRejectsInvalidRelayedAddress scripts a server whose Allocate
// success reports an uncanonicalizable relayed address. Allocate must release
// the server-side allocation with a lifetime-0 Refresh, clear the client's
// allocation pointer, and return ErrInvalidRelayedAddress.
func TestAllocateRejectsInvalidRelayedAddress(t *testing.T) {
	serverSock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	firstRefresh := make(chan []byte, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := scriptInvalidRelayedServer(serverSock, firstRefresh); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("invalid relay server: %v", err)
		}
	}()
	t.Cleanup(func() {
		assert.NoError(t, serverSock.Close())
		<-done
	})

	clientSock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { closeE2EResource(t, clientSock) })

	turnClient, err := NewClient(&ClientConfig{
		Conn:     clientSock,
		Server:   netip.MustParseAddrPort(serverSock.LocalAddr().String()),
		Username: testUsername,
		Password: testPassword,
	})
	require.NoError(t, err)
	startTestPump(t, turnClient, clientSock)
	defer turnClient.Close()

	alloc, err := turnClient.Allocate(context.Background())
	require.ErrorIs(t, err, ErrInvalidRelayedAddress)
	assert.Nil(t, alloc)

	select {
	case raw := <-firstRefresh:
		requireRefreshLifetime(t, raw, 0)
	case <-time.After(5 * time.Second):
		assert.Fail(t, "no deallocate Refresh observed for the rejected allocation")
	}

	assert.Nil(t, turnClient.relayedUDPConn(), "the rejected allocation must never be published")
}

// TestDeletedSurfaceDoesNotResolve pins the negative API contract: the moved
// PrepareUDPPeer, the deleted deadline/LocalAddr surface, the deleted Listen
// second idiom, the removed LoggerFactory seam, and internal destination
// authority must not resolve.
func TestDeletedSurfaceDoesNotResolve(t *testing.T) {
	_, ok := reflect.TypeFor[*Client]().MethodByName("PrepareUDPPeer")
	assert.False(t, ok, "Client.PrepareUDPPeer moved to Allocation.PreparePeer")

	for _, name := range []string{"SetReadDeadline", "SetWriteDeadline", "SetDeadline", "LocalAddr"} {
		_, found := reflect.TypeFor[*Allocation]().MethodByName(name)
		assert.False(t, found, "Allocation must not expose %s", name)
	}

	_, ok = reflect.TypeFor[*Client]().MethodByName("Listen")
	assert.False(t, ok, "Client.Listen is deleted: the consumer owns the read pump")

	_, ok = reflect.TypeFor[ClientConfig]().FieldByName("LoggerFactory")
	assert.False(t, ok, "ClientConfig.LoggerFactory is deleted: the module does not log")

	allocationConfig := reflect.TypeFor[client.AllocationConfig]()
	_, ok = allocationConfig.FieldByName("ServerAddr")
	assert.False(t, ok, "AllocationConfig.ServerAddr would restore internal destination authority")

	writeTo, ok := allocationConfig.FieldByName("WriteTo")
	require.True(t, ok)
	assert.Equal(t, 1, writeTo.Type.NumIn(), "Allocation raw writes accept bytes only")

	performTransaction, ok := allocationConfig.FieldByName("PerformTransaction")
	require.True(t, ok)
	require.Equal(t, 2, performTransaction.Type.NumIn())
	assert.Equal(t, reflect.TypeFor[*stun.Message](), performTransaction.Type.In(0))
	assert.Equal(t, reflect.TypeFor[<-chan struct{}](), performTransaction.Type.In(1))

	startTransaction, ok := allocationConfig.FieldByName("StartTransaction")
	require.True(t, ok)
	assert.Equal(t, 1, startTransaction.Type.NumIn(), "fire-and-forget Allocation transactions accept one message")

	_, ok = allocationConfig.FieldByName("RelayedAddr")
	assert.False(t, ok, "the canonical relayed address belongs only to the root Allocation")

	onDeallocated, ok := allocationConfig.FieldByName("OnDeallocated")
	require.True(t, ok)
	assert.Equal(t, 0, onDeallocated.Type.NumIn(), "deallocation notification carries no unused address")

	_, ok = reflect.TypeFor[*client.UDPConn]().MethodByName("LocalAddr")
	assert.False(t, ok, "UDPConn does not own or expose the relayed address")
}

func TestPreparePeerRejectsOtherRelayFamily(t *testing.T) {
	script := &scriptedAllocationScript{}
	allocation, _ := newScriptedAllocation(t, script)
	peer := netip.MustParseAddrPort("[2001:db8::1]:5500")
	err := allocation.PreparePeer(t.Context(), peer)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrInvalidPeer)
	require.Zero(t, script.permissionCount.Load())
	require.Zero(t, script.bindingCount.Load())
	_, err = allocation.WriteTo([]byte("data"), peer)
	require.ErrorIs(t, err, ErrNotPrepared)
}

func TestPreparePeerMismatchPreservesCancellationAndClosure(t *testing.T) {
	a, _ := newScriptedAllocation(t, &scriptedAllocationScript{})
	other := netip.MustParseAddrPort("[2001:db8::1]:5500")
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("caller stopped")
	cancel(cause)
	require.ErrorIs(t, a.PreparePeer(ctx, other), cause)
	require.NoError(t, a.Close())
	require.ErrorIs(t, a.PreparePeer(t.Context(), other), net.ErrClosed)
	require.ErrorIs(t, a.PreparePeer(ctx, other), cause)
}
