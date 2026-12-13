// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllocationAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := newPrepareGate(t)
		defer gate.release()
		var sent [][stun.TransactionIDSize]byte
		registry := NewTransactionRegistry(func(raw []byte) (int, error) {
			msg := &stun.Message{Raw: raw}
			if err := msg.Decode(); err != nil {
				return 0, err
			}
			sent = append(sent, msg.TransactionID)

			return len(raw), nil
		}, time.Second)
		defer registry.AbortCurrent()

		config := testAllocationConfig(&testConnScript{})
		var delayed, release *stun.Message
		config.PerformTransaction = func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error) {
			delayed = msg
			<-gate.done

			return registry.Perform(msg, config.Integrity, sealed)
		}
		config.StartTransaction = func(msg *stun.Message) error {
			release = msg

			return registry.Start(msg, config.Integrity)
		}
		conn := NewUDPConn(config, registry.AbortCurrent)
		peer := netip.MustParseAddrPort("192.0.2.1:9000")
		waiter := make(chan error, 1)
		go func() { waiter <- conn.PreparePeer(t.Context(), peer) }()
		synctest.Wait()
		require.NotNil(t, delayed)
		require.Equal(t, stun.MethodCreatePermission, delayed.Type.Method)
		perm := conn.permMap.getOrCreate(peer)
		attempt, fresh := perm.beginOrJoin()
		require.False(t, fresh)

		joined := make(chan error, 1)
		go func() { joined <- conn.Close() }()
		synctest.Wait()
		require.NotNil(t, release)
		require.Equal(t, [][stun.TransactionIDSize]byte{release.TransactionID}, sent)
		require.ErrorIs(t, <-waiter, net.ErrClosed)
		require.Empty(t, joined)

		gate.release()
		synctest.Wait()
		assert.NotContains(t, sent, delayed.TransactionID)
		require.Len(t, joined, 1, "Close must join without advancing to a retry")
		require.NoError(t, <-joined)
		<-attempt.done
		require.ErrorIs(t, attempt.result(), net.ErrClosed)
		assert.Equal(t, []netip.AddrPort{peer}, conn.permMap.addrs())
	})
}

func TestAllocationAdmissionAbortDuringSelfSeal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewTransactionRegistry(func(raw []byte) (int, error) {
			return len(raw), nil
		}, time.Second)
		defer registry.AbortCurrent()
		config := testAllocationConfig(&testConnScript{
			startTransaction: func(*stun.Message) error { return errFake },
		})
		config.PerformTransaction = func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error) {
			return registry.Perform(msg, config.Integrity, sealed)
		}
		conn := NewUDPConn(config, registry.AbortCurrent)
		peer := netip.MustParseAddrPort("192.0.2.2:9000")
		perm := conn.permMap.getOrCreate(peer)
		attempt, fresh := perm.beginOrJoin()
		require.True(t, fresh)
		require.True(t, conn.startPermissionAttempt(perm, peer))
		synctest.Wait()
		require.Len(t, registry.live, 1)

		// A stale-nonce exhaustion and the failed Release both belong to
		// the terminal cause. Neither should restart the permission worker.
		conn.startClose(errTryAgain)
		require.ErrorIs(t, conn.Close(), errFake)
		<-attempt.done
		require.ErrorIs(t, attempt.result(), net.ErrClosed)
		require.ErrorIs(t, attempt.result(), errTryAgain)
		require.ErrorIs(t, attempt.result(), errFake)
		assert.Equal(t, []netip.AddrPort{peer}, conn.permMap.addrs())
	})
}

func TestAllocationAdmissionLatePermissionRefreshAcrossReuse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := newPrepareGate(t)
		defer gate.release()
		config := testAllocationConfig(&testConnScript{})
		var sent [][stun.TransactionIDSize]byte
		var registry *TransactionRegistry
		registry = NewTransactionRegistry(func(raw []byte) (int, error) {
			msg := &stun.Message{Raw: raw}
			if err := msg.Decode(); err != nil {
				return 0, err
			}
			sent = append(sent, msg.TransactionID)
			registry.Complete(stun.MustBuild(stun.NewTransactionIDSetter(msg.TransactionID),
				stun.NewType(msg.Type.Method, stun.ClassSuccessResponse), config.Integrity))

			return len(raw), nil
		}, time.Second)
		defer registry.AbortCurrent()
		config.PermissionRefreshInterval = time.Second
		var refreshing bool
		var delayed *stun.Message
		config.PerformTransaction = func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error) {
			if refreshing {
				delayed = msg
				<-gate.done
			}

			return registry.Perform(msg, config.Integrity, sealed)
		}
		old := NewUDPConn(config, registry.AbortCurrent)
		peer := netip.MustParseAddrPort("192.0.2.3:9000")
		require.NoError(t, old.PreparePeer(t.Context(), peer))
		bound := requireBinding(t, old.bindingMgr, peer)
		refreshing = true
		defer func() {
			gate.release()
			_ = old.Close()
		}()
		require.NoError(t, old.Activate(func() {}))
		time.Sleep(time.Second)
		synctest.Wait()
		require.NotNil(t, delayed)
		require.Equal(t, stun.MethodCreatePermission, delayed.Type.Method)
		old.startClose(errTryAgain)

		config.PerformTransaction = func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error) {
			return registry.Perform(msg, config.Integrity, sealed)
		}
		next := NewUDPConn(config, registry.AbortCurrent)
		require.NoError(t, next.PreparePeer(t.Context(), peer))
		require.Len(t, sent, 4)
		gate.release()
		require.ErrorIs(t, old.Close(), errTryAgain)
		assert.NotContains(t, sent, delayed.TransactionID)
		assert.Len(t, sent, 4)
		assert.NoError(t, bound.writeAccess(time.Now()), "shutdown must not terminalize the binding")
		require.NoError(t, next.Close())
	})
}
