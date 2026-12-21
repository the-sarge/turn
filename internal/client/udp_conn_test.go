// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
)

// timeoutError simulates a transaction failure whose Timeout() is true, like
// an exhausted retransmission budget.
type timeoutError struct {
	msg string
}

func newTimeoutError(msg string) error {
	return &timeoutError{
		msg: msg,
	}
}

func (e *timeoutError) Error() string {
	return e.msg
}

func requireBinding(t *testing.T, mgr *bindingManager, peer netip.AddrPort) *binding {
	t.Helper()

	bound, ok := mgr.getOrCreate(peer)
	require.True(t, ok)

	return bound
}

func (e *timeoutError) Timeout() bool {
	return true
}

func TestNewUDPConnRejectsMissingAbortBeforeStartingWork(t *testing.T) {
	mock := &testConnScript{}
	var conn *UDPConn

	require.Panics(t, func() {
		conn = NewUDPConn(testAllocationConfig(mock), nil)
	})
	if conn != nil {
		_ = conn.Close()
	}
}

func TestNewUDPConnBuildsUnstartedAndClosesOnce(t *testing.T) {
	var releases atomic.Int32
	mock := &testConnScript{
		startTransaction: func(msg *stun.Message) error {
			if msg.Type.Method == stun.MethodRefresh {
				releases.Add(1)
			}

			return nil
		},
	}
	conn := newTestConn(t, mock)

	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())
	require.NoError(t, conn.Close())
	assert.Equal(t, int32(1), releases.Load())
	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())

	var callbackCount atomic.Int32
	require.NoError(t, conn.Activate(func() {
		callbackCount.Add(1)
	}))
	assert.Zero(t, callbackCount.Load())
	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())
}

func TestUDPConnActivatePublishesBeforeStartingTimers(t *testing.T) {
	mock := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return new(stun.Message), nil
		},
	}
	conn := NewUDPConn(testAllocationConfig(mock), func() {})
	t.Cleanup(func() { _ = conn.Close() })

	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())

	var callbackCount atomic.Int32
	require.NoError(t, conn.Activate(func() {
		assert.False(t, conn.refreshAllocTimer.IsRunning())
		assert.False(t, conn.refreshPermsTimer.IsRunning())
		assert.False(t, conn.checkBindingsTimer.IsRunning())
		callbackCount.Add(1)
	}))

	assert.True(t, conn.refreshAllocTimer.IsRunning())
	assert.True(t, conn.refreshPermsTimer.IsRunning())
	assert.True(t, conn.checkBindingsTimer.IsRunning())
	assert.Equal(t, int32(1), callbackCount.Load())

	require.NoError(t, conn.Activate(func() {
		callbackCount.Add(1)
	}))
	assert.True(t, conn.refreshAllocTimer.IsRunning())
	assert.True(t, conn.refreshPermsTimer.IsRunning())
	assert.True(t, conn.checkBindingsTimer.IsRunning())
	assert.Equal(t, int32(1), callbackCount.Load())
}

func TestUDPConnZeroLifetimeActivationTerminalizesOnce(t *testing.T) {
	var releases atomic.Int32
	mock := &testConnScript{
		startTransaction: func(*stun.Message) error {
			releases.Add(1)

			return nil
		},
	}
	config := testAllocationConfig(mock)
	config.Lifetime = 0
	conn := newUDPConn(config, func() {})

	var callbackCount atomic.Int32
	err := conn.Activate(func() {
		callbackCount.Add(1)
	})
	require.ErrorIs(t, err, ErrAllocationRefreshFailed)
	assert.Zero(t, callbackCount.Load())
	assert.Equal(t, int32(1), releases.Load())
	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())

	require.NoError(t, conn.Activate(func() {
		callbackCount.Add(1)
	}))
	assert.Zero(t, callbackCount.Load())
	assert.Equal(t, int32(1), releases.Load())
	require.ErrorIs(t, conn.Close(), ErrAllocationRefreshFailed)
	assert.Equal(t, int32(1), releases.Load())
}

func TestUDPConnPositiveRefreshKeepsInitialCadence(t *testing.T) {
	const updatedLifetime = 30 * time.Second
	mock := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return stun.MustBuild(
				stun.NewType(stun.MethodRefresh, stun.ClassSuccessResponse),
				proto.Lifetime{Duration: updatedLifetime},
			), nil
		},
	}
	config := testAllocationConfig(mock)
	config.Lifetime = time.Second
	conn := newUDPConn(config, func() {})
	t.Cleanup(func() { _ = conn.Close() })

	assert.Equal(t, 500*time.Millisecond, conn.refreshAllocTimer.interval)
	_, refreshErr := conn.refreshAllocation(time.Second)
	require.NoError(t, refreshErr)
	assert.Equal(t, updatedLifetime, conn.lifetime())
	assert.Equal(t, 500*time.Millisecond, conn.refreshAllocTimer.interval,
		"a later positive grant must not reschedule the initial cadence")
}

func TestUDPConnZeroRefreshReturnsTerminalBeforeStoring(t *testing.T) {
	const initialLifetime = time.Second
	mock := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return stun.MustBuild(
				stun.NewType(stun.MethodRefresh, stun.ClassSuccessResponse),
				proto.Lifetime{Duration: 0},
			), nil
		},
	}
	config := testAllocationConfig(mock)
	config.Lifetime = initialLifetime
	conn := newUDPConn(config, func() {})
	t.Cleanup(func() { _ = conn.Close() })

	_, refreshErr := conn.refreshAllocation(initialLifetime)
	require.ErrorIs(t, refreshErr, errZeroRemainingLifetime)
	assert.Equal(t, initialLifetime, conn.lifetime())
}

func TestUDPConnRefreshSelfSealStopsActivatedTimers(t *testing.T) {
	mock := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return nil, errFake
		},
	}
	conn := newTestConn(t, mock)
	require.NoError(t, conn.Activate(func() {}))

	conn.onRefreshTimers(timerIDRefreshAlloc)

	assert.False(t, conn.refreshAllocTimer.IsRunning())
	assert.False(t, conn.refreshPermsTimer.IsRunning())
	assert.False(t, conn.checkBindingsTimer.IsRunning())
	assert.ErrorIs(t, conn.Close(), ErrAllocationRefreshFailed)
}

func TestUDPConnHandleDataIndicationOwnsQueuedPayload(t *testing.T) {
	conn := UDPConn{
		readCh:  make(chan *inboundData, 1),
		closeCh: make(chan struct{}),
	}
	peer := netip.MustParseAddrPort("192.0.2.10:5000")
	payload := []byte("hello")

	conn.HandleDataIndication(payload, peer)
	payload[0] = 'j'

	buf := make([]byte, len(payload))
	n, from, err := conn.ReadFrom(buf)
	require.NoError(t, err)
	assert.Equal(t, len(payload), n)
	assert.Equal(t, peer, from)
	assert.Equal(t, []byte("hello"), buf)
}

func TestUDPConnHandleDataIndicationSilentlyDiscardsAfterSeal(t *testing.T) {
	conn := UDPConn{
		readCh:  make(chan *inboundData, 1),
		closeCh: make(chan struct{}),
	}
	close(conn.closeCh)

	conn.HandleDataIndication([]byte("late"), netip.MustParseAddrPort("192.0.2.10:5000"))

	assert.Empty(t, conn.readCh)
}

func TestUDPConnHandleChannelDataDeliversAssignedUnpreparedBinding(t *testing.T) {
	peer := netip.MustParseAddrPort("192.0.2.20:6000")
	bindingMgr := newBindingManager()
	bound := requireBinding(t, bindingMgr, peer)
	conn := UDPConn{
		bindingMgr: bindingMgr,
		readCh:     make(chan *inboundData, 1),
		closeCh:    make(chan struct{}),
	}
	payload := []byte("bound")

	handled := conn.HandleChannelData(payload, bound.number)
	payload[0] = 'x'

	assert.True(t, handled)
	require.ErrorIs(t, bound.writeAccess(time.Now()), ErrNotPrepared,
		"inbound ChannelData must not establish prepared write access")
	buf := make([]byte, len(payload))
	n, from, err := conn.ReadFrom(buf)
	require.NoError(t, err)
	assert.Equal(t, len(payload), n)
	assert.Equal(t, peer, from)
	assert.Equal(t, []byte("bound"), buf)
}

func newInboundDeliveryConn(t *testing.T) *UDPConn {
	t.Helper()

	return newTestConn(t, &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return nil, nil
		},
	})
}

func TestUDPConnDecodedDeliveryQueueAndSealDispositions(t *testing.T) {
	peer := netip.MustParseAddrPort("192.0.2.30:7000")
	conn := newInboundDeliveryConn(t)
	bound := requireBinding(t, conn.bindingMgr, peer)

	other := netip.MustParseAddrPort("192.0.2.31:7001")
	conn.HandleDataIndication([]byte("first"), other)
	require.True(t, conn.HandleChannelData([]byte("second"), bound.number))
	require.Len(t, conn.readCh, 2)
	require.NoError(t, conn.Close())
	require.Len(t, conn.readCh, 2, "seal must preserve queued data")

	conn.HandleDataIndication([]byte("late indication"), peer)
	assert.True(t, conn.HandleChannelData([]byte("late known channel"), bound.number))
	assert.True(t, conn.HandleChannelData([]byte("late unknown channel"), bound.number+1))

	// ReadFrom may choose closure even with data ready. Inspect the queue
	// directly to check that neither seal nor late delivery changed it.
	require.Len(t, conn.readCh, 2)
	for _, want := range []inboundData{
		{data: []byte("first"), from: other},
		{data: []byte("second"), from: peer},
	} {
		select {
		case got := <-conn.readCh:
			require.NotNil(t, got)
			assert.Equal(t, want.from, got.from)
			assert.Equal(t, want.data, got.data)
		default:
			t.Fatalf("missing queued datagram from %v", want.from)
		}
	}
	select {
	case <-conn.readCh:
		t.Fatal("drained queue must remain open and empty after seal")
	default:
	}
}

func TestUDPConnDecodedDeliveryDropsWhenQueueIsFull(t *testing.T) {
	peers := []netip.AddrPort{
		netip.MustParseAddrPort("192.0.2.40:8000"),
		netip.MustParseAddrPort("192.0.2.41:8001"),
	}
	conn := newInboundDeliveryConn(t)
	bound := requireBinding(t, conn.bindingMgr, peers[0])
	size := cap(conn.readCh)
	require.Positive(t, size)
	for i := range size {
		conn.HandleDataIndication([]byte(strconv.Itoa(i)), peers[i%len(peers)])
	}
	require.Len(t, conn.readCh, size)

	conn.HandleDataIndication([]byte("dropped indication"), peers[0])
	assert.True(t, conn.HandleChannelData([]byte("dropped known channel"), bound.number),
		"a known channel remains handled when its payload is dropped")
	assert.False(t, conn.HandleChannelData([]byte("unknown channel"), bound.number+1))

	buf := make([]byte, 32)
	for i := range size {
		require.Len(t, conn.readCh, size-i)
		n, from, err := conn.ReadFrom(buf)
		require.NoError(t, err)
		require.Equal(t, strconv.Itoa(i), string(buf[:n]), "queue position %d", i)
		require.Equal(t, peers[i%len(peers)], from, "queue position %d", i)
	}
	assert.Empty(t, conn.readCh)
}

func TestUDPConnDecodedDeliveryPreservesShortBufferError(t *testing.T) {
	conn := newInboundDeliveryConn(t)
	markerPeer := netip.MustParseAddrPort("192.0.2.51:9001")
	conn.HandleDataIndication([]byte("payload"), netip.MustParseAddrPort("192.0.2.50:9000"))
	conn.HandleDataIndication([]byte("end"), markerPeer)
	require.Len(t, conn.readCh, 2)

	buf := make([]byte, 3)
	n, from, err := conn.ReadFrom(buf)
	require.ErrorIs(t, err, io.ErrShortBuffer)
	assert.Zero(t, n)
	assert.Equal(t, netip.AddrPort{}, from)
	assert.Equal(t, "pay", string(buf))

	require.Len(t, conn.readCh, 1, "only the marker should remain")
	n, from, err = conn.ReadFrom(buf)
	require.NoError(t, err)
	assert.Equal(t, "end", string(buf[:n]))
	assert.Equal(t, markerPeer, from)
	assert.Empty(t, conn.readCh)
}

func assertRequestShape(
	t *testing.T,
	actual *stun.Message,
	wantAttrs []stun.AttrType,
	setters ...stun.Setter,
) {
	t.Helper()

	gotAttrs := make([]stun.AttrType, 0, len(actual.Attributes))
	for _, attr := range actual.Attributes {
		gotAttrs = append(gotAttrs, attr.Type)
	}
	assert.Equal(t, wantAttrs, gotAttrs, "TURN request attribute order")

	expectedSetters := make([]stun.Setter, 0, len(setters)+1)
	expectedSetters = append(expectedSetters, stun.NewTransactionIDSetter(actual.TransactionID))
	expectedSetters = append(expectedSetters, setters...)
	expected := stun.MustBuild(expectedSetters...)
	assert.Equal(t, expected.Raw, actual.Raw, "TURN request normalized to the generated transaction ID")
}

func TestUDPConnReleaseUsesStartTransactionAndPreservesRequest(t *testing.T) {
	startCalls := 0
	config := testAllocationConfig(&testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			require.Fail(t, "release used the waited transaction crossing")

			return nil, errFake
		},
	})
	config.StartTransaction = func(msg *stun.Message) error {
		startCalls++
		assertRequestShape(t, msg, []stun.AttrType{
			stun.AttrLifetime,
			stun.AttrUsername,
			stun.AttrRealm,
			stun.AttrNonce,
			stun.AttrMessageIntegrity,
			stun.AttrFingerprint,
		},
			stun.NewType(stun.MethodRefresh, stun.ClassRequest),
			proto.Lifetime{Duration: 0},
			config.Username,
			config.Realm,
			config.Nonce,
			config.Integrity,
			stun.Fingerprint,
		)

		return nil
	}
	conn := newUDPConn(config, func() {})

	require.NoError(t, conn.Close())
	assert.Equal(t, 1, startCalls)
}

func TestRefreshAllocationPreservesRequestAndRetriesStaleNonce(t *testing.T) {
	const lifetime = time.Hour
	username := stun.NewUsername("user")
	realm := stun.NewRealm("realm")
	integrity := stun.NewShortTermIntegrity("pass")
	oldNonce := stun.NewNonce("nonce")
	freshNonce := stun.NewNonce("fresh-nonce")

	for _, tt := range []struct {
		name       string
		staleFirst bool
		wantCalls  int
	}{
		{name: "ordinary success", wantCalls: 1},
		{name: "438 then success", staleFirst: true, wantCalls: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			script := &testConnScript{
				performTransaction: func(msg *stun.Message) (*stun.Message, error) {
					calls++
					nonce := oldNonce
					if calls > 1 {
						nonce = freshNonce
					}
					assertRequestShape(t, msg, []stun.AttrType{
						stun.AttrLifetime,
						stun.AttrUsername,
						stun.AttrRealm,
						stun.AttrNonce,
						stun.AttrMessageIntegrity,
						stun.AttrFingerprint,
					},
						stun.NewType(stun.MethodRefresh, stun.ClassRequest),
						proto.Lifetime{Duration: lifetime},
						username,
						realm,
						nonce,
						integrity,
						stun.Fingerprint,
					)
					if tt.staleFirst && calls == 1 {
						return stun.MustBuild(
							stun.NewType(stun.MethodRefresh, stun.ClassErrorResponse),
							stun.ErrorCodeAttribute{Code: stun.CodeStaleNonce, Reason: []byte("Stale Nonce")},
							freshNonce,
						), nil
					}

					return stun.MustBuild(
						stun.NewType(stun.MethodRefresh, stun.ClassSuccessResponse),
						proto.Lifetime{Duration: lifetime},
					), nil
				},
			}
			conn := newTestConn(t, script)

			conn.refreshAllocationWithRetries()

			assert.Equal(t, tt.wantCalls, calls)
			assert.Equal(t, lifetime, conn.lifetime())
			if tt.staleFirst {
				assert.Equal(t, freshNonce, conn.nonce())
			} else {
				assert.Equal(t, oldNonce, conn.nonce())
			}
		})
	}
}

func TestPermissionAndBindingRequestShapes(t *testing.T) {
	username := stun.NewUsername("user")
	realm := stun.NewRealm("realm")
	integrity := stun.NewShortTermIntegrity("pass")
	nonce := stun.NewNonce("nonce")
	peerA := netip.MustParseAddrPort("192.0.2.1:5000")
	peerB := netip.MustParseAddrPort("192.0.2.2:6000")
	var bound *binding
	script := &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			switch msg.Type.Method {
			case stun.MethodCreatePermission:
				assertRequestShape(t, msg, []stun.AttrType{
					stun.AttrXORPeerAddress,
					stun.AttrXORPeerAddress,
					stun.AttrUsername,
					stun.AttrRealm,
					stun.AttrNonce,
					stun.AttrMessageIntegrity,
					stun.AttrFingerprint,
				},
					stun.NewType(stun.MethodCreatePermission, stun.ClassRequest),
					peerAddress(peerA),
					peerAddress(peerB),
					username,
					realm,
					nonce,
					integrity,
					stun.Fingerprint,
				)

				return stun.MustBuild(
					stun.NewType(stun.MethodCreatePermission, stun.ClassSuccessResponse),
				), nil
			case stun.MethodChannelBind:
				assertRequestShape(t, msg, []stun.AttrType{
					stun.AttrXORPeerAddress,
					stun.AttrChannelNumber,
					stun.AttrUsername,
					stun.AttrRealm,
					stun.AttrNonce,
					stun.AttrMessageIntegrity,
					stun.AttrFingerprint,
				},
					stun.NewType(stun.MethodChannelBind, stun.ClassRequest),
					peerAddress(peerA),
					proto.ChannelNumber(bound.number),
					username,
					realm,
					nonce,
					integrity,
					stun.Fingerprint,
				)

				return stun.MustBuild(
					stun.NewType(stun.MethodChannelBind, stun.ClassSuccessResponse),
				), nil
			default:
				return nil, errFake
			}
		},
	}
	conn := newTestConn(t, script)
	bound = requireBinding(t, conn.bindingMgr, peerA)

	_, permErr := conn.CreatePermissions(peerA, peerB)
	require.NoError(t, permErr)
	_, bindErr := conn.bind(bound)
	require.NoError(t, bindErr)
}

func channelBindStaleNonceResponse() *stun.Message {
	return stun.MustBuild(
		stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
		stun.CodeStaleNonce,
		stun.NewNonce("new-nonce-123"),
	)
}

func channelBindBadRequestResponse() *stun.Message {
	return stun.MustBuild(
		stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
		stun.ErrorCodeAttribute{Code: stun.CodeBadRequest, Reason: []byte("Bad Request")},
	)
}

func TestUDPConnMaybeBind(t *testing.T) {
	t.Run("fresh success becomes preparable", func(t *testing.T) {
		conn := newTestConn(t, &testConnScript{
			performTransaction: func(*stun.Message) (*stun.Message, error) {
				return new(stun.Message), nil
			},
		})
		bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))

		conn.maybeBind(bound)
		assert.Eventually(t, func() bool {
			bound.muBind.Lock()
			defer bound.muBind.Unlock()

			return bound.attempt == nil
		}, 5*time.Second, 10*time.Millisecond)
		final, err := bound.preparationAccess(time.Now())
		assert.True(t, final)
		assert.NoError(t, err)
	})

	t.Run("recent confirmation does not refresh", func(t *testing.T) {
		var attempts atomic.Int32
		conn := newTestConn(t, &testConnScript{
			performTransaction: func(*stun.Message) (*stun.Message, error) {
				attempts.Add(1)

				return new(stun.Message), nil
			},
		})
		bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))
		confirmBindingAt(t, bound, time.Now())

		conn.maybeBind(bound)
		assert.Equal(t, int32(0), attempts.Load())
	})

	t.Run("stale confirmation refreshes", func(t *testing.T) {
		var attempts atomic.Int32
		conn := newTestConn(t, &testConnScript{
			performTransaction: func(*stun.Message) (*stun.Message, error) {
				attempts.Add(1)

				return new(stun.Message), nil
			},
		})
		bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))
		confirmBindingAt(t, bound, time.Now().Add(-defaultBindingRefreshInterval-time.Minute))

		conn.maybeBind(bound)
		assert.Eventually(t, func() bool { return attempts.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	})
}

func TestUDPConnBind(t *testing.T) {
	tests := []struct {
		name                string
		transactionFn       func(*stun.Message) (*stun.Message, error)
		expectErr           error
		expectErrContains   string
		expectBadRequest    bool
		expectTurnErrorCode stun.ErrorCode
		expectNonceChanged  bool
	}{
		{
			name: "PerformTransaction returns error",
			transactionFn: func(*stun.Message) (*stun.Message, error) {
				return nil, errFake
			},
			expectErr: errFake,
		},
		{
			name: "ErrorResponse with CodeStaleNonce triggers nonce update",
			transactionFn: func(*stun.Message) (*stun.Message, error) {
				return channelBindStaleNonceResponse(), nil
			},
			expectErr:          errTryAgain,
			expectNonceChanged: true,
		},
		{
			name: "ErrorResponse with error code returns cannot bind channel error",
			transactionFn: func(*stun.Message) (*stun.Message, error) {
				res := stun.MustBuild(
					stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
					stun.ErrorCodeAttribute{Code: stun.CodeForbidden, Reason: []byte("Forbidden")},
				)

				return res, nil
			},
			expectErr:           errCannotBindChannel,
			expectErrContains:   "received error",
			expectTurnErrorCode: stun.CodeForbidden,
		},
		{
			name: "ErrorResponse with CodeBadRequest is detectable",
			transactionFn: func(*stun.Message) (*stun.Message, error) {
				res := stun.MustBuild(
					stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
					stun.ErrorCodeAttribute{Code: stun.CodeBadRequest, Reason: []byte("Bad Request")},
				)

				return res, nil
			},
			expectErr:           errCannotBindChannel,
			expectErrContains:   "received error",
			expectBadRequest:    true,
			expectTurnErrorCode: stun.CodeBadRequest,
		},
		{
			name: "ErrorResponse without error code returns unexpected response type error",
			transactionFn: func(*stun.Message) (*stun.Message, error) {
				res := stun.MustBuild(
					stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
				)

				return res, nil
			},
			expectErr:         errCannotBindChannel,
			expectErrContains: "unexpected response type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn := newTestConn(t, &testConnScript{performTransaction: tt.transactionFn})
			bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))

			nonceT0 := conn.nonce()

			_, err := conn.bind(bound)
			if tt.expectErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tt.expectErr)
			}
			if tt.expectErrContains != "" {
				require.ErrorContains(t, err, tt.expectErrContains)
			}
			assert.Equal(t, tt.expectBadRequest, errors.Is(err, errChannelBindBadRequest))
			var turnErr *stun.TurnError
			if tt.expectTurnErrorCode != 0 {
				require.ErrorAs(t, err, &turnErr)
				assert.Equal(t, tt.expectTurnErrorCode, turnErr.ErrorCodeAttr.Code)
			} else {
				assert.NotErrorAs(t, err, &turnErr, "response class must remain untyped")
			}

			// Binding should remain so we don't re-bind the same peer with a different channel number
			// after a lost/failed ChannelBind transaction.
			assert.NotEmpty(t, conn.bindingMgr.chanMap)
			assert.NotEmpty(t, conn.bindingMgr.addrMap)
			b2, ok := conn.bindingMgr.findByAddr(bound.addr)
			assert.True(t, ok)
			assert.Equal(t, bound.number, b2.number)

			nonceT1 := conn.nonce()
			if tt.expectNonceChanged {
				assert.NotEqual(t, nonceT0, nonceT1, "should change")
				assert.NotEmpty(t, nonceT1, "should be non-empty")
			} else {
				assert.Equal(t, nonceT0, nonceT1, "should remain unchanged")
			}
		})
	}
}

func TestUDPConnBindChannelExhaustsStaleNonceRetries(t *testing.T) {
	var attempts atomic.Int32
	conn := newTestConn(t, &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			attempts.Add(1)

			return channelBindStaleNonceResponse(), nil
		},
	})
	bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))

	token, class, started := bound.beginAttempt(time.Now(), defaultBindingRefreshInterval)
	require.True(t, started)
	allowPrior, err := conn.bindChannel(bound, token, class)
	require.NoError(t, err, "the permanent exhausted-retry cause lives only in readiness")
	assert.False(t, allowPrior)
	assert.Equal(t, int32(maxRetryAttempts), attempts.Load())
	final, readinessErr := bound.preparationAccess(time.Now())
	assert.True(t, final)
	require.ErrorIs(t, readinessErr, errTryAgain)
	var turnErr *stun.TurnError
	assert.NotErrorAs(t, readinessErr, &turnErr, "438 retry exhaustion must not become a typed TURN error")
}

func TestUDPConnMaybeBindRetriesUnknownBinding(t *testing.T) {
	var failed atomic.Bool

	conn := newTestConn(t, &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			if failed.CompareAndSwap(false, true) {
				return nil, errFake
			}

			return new(stun.Message), nil
		},
	})
	bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))
	originalCh := bound.number

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		bound.muBind.Lock()
		defer bound.muBind.Unlock()

		return bound.attempt == nil
	}, 5*time.Second, 10*time.Millisecond)
	final, err := bound.preparationAccess(time.Now())
	assert.False(t, final)
	require.NoError(t, err)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		final, err = bound.preparationAccess(time.Now())

		return final && err == nil
	}, 5*time.Second, 10*time.Millisecond)

	b2, ok := conn.bindingMgr.findByAddr(bound.addr)
	assert.True(t, ok)
	assert.Equal(t, originalCh, b2.number)
}

func TestUDPConnChannelBindBadRequestClosesAllocation(t *testing.T) {
	peerAddr := netip.MustParseAddrPort("127.0.0.1:50000")
	deallocatedCh := make(chan struct{}, 1)
	refreshLifetimeCh := make(chan time.Duration, 1)
	refreshErrCh := make(chan error, 1)

	script := &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			switch msg.Type.Method {
			case stun.MethodChannelBind:
				return stun.MustBuild(
						stun.NewType(stun.MethodChannelBind, stun.ClassErrorResponse),
						stun.ErrorCodeAttribute{Code: stun.CodeBadRequest, Reason: []byte("Bad Request")},
					),
					nil
			case stun.MethodRefresh:
				return nil, errFake
			default:
				return nil, errFake
			}
		},
		startTransaction: func(msg *stun.Message) error {
			if msg.Type.Method == stun.MethodRefresh {
				var lifetime proto.Lifetime
				if err := lifetime.GetFrom(msg); err != nil {
					refreshErrCh <- err
				} else {
					refreshLifetimeCh <- lifetime.Duration
				}
			}

			return nil
		},
		onDeallocated: func() {
			deallocatedCh <- struct{}{}
		},
	}

	conn := newTestConn(t, script)

	bound := requireBinding(t, conn.bindingMgr, peerAddr)
	conn.maybeBind(bound)

	assert.Eventually(t, func() bool {
		return conn.isClosed()
	}, 5*time.Second, 10*time.Millisecond)

	select {
	case err := <-refreshErrCh:
		require.NoError(t, err)
	default:
	}
	select {
	case <-deallocatedCh:
	case <-time.After(5 * time.Second):
		assert.Fail(t, "timed out waiting for deallocation callback")
	}

	select {
	case lifetime := <-refreshLifetimeCh:
		assert.Equal(t, time.Duration(0), lifetime)
	case <-time.After(5 * time.Second):
		assert.Fail(t, "timed out waiting for refresh deallocation")
	}

	_, err := conn.WriteTo([]byte("still closed"), peerAddr)
	require.ErrorIs(t, err, net.ErrClosed)
	var turnErr *stun.TurnError
	require.ErrorAs(t, err, &turnErr)
	assert.Equal(t, stun.CodeBadRequest, turnErr.ErrorCodeAttr.Code)

	closeErr := conn.Close()
	require.ErrorAs(t, closeErr, &turnErr)
	assert.Equal(t, stun.CodeBadRequest, turnErr.ErrorCodeAttr.Code)
}

func TestUDPConnChannelBindBadRequestAfterUnknownBindingClosesAllocation(t *testing.T) {
	peerAddr := netip.MustParseAddrPort("127.0.0.1:1234")
	var channelBindAttempts atomic.Int32
	deallocatedCh := make(chan struct{}, 1)

	script := &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			switch msg.Type.Method {
			case stun.MethodChannelBind:
				if channelBindAttempts.Add(1) == 1 {
					return nil, errFake
				}

				return channelBindBadRequestResponse(), nil
			default:
				return nil, errFake
			}
		},
		onDeallocated: func() {
			deallocatedCh <- struct{}{}
		},
	}
	conn := newTestConn(t, script)

	bound := requireBinding(t, conn.bindingMgr, peerAddr)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		bound.muBind.Lock()
		defer bound.muBind.Unlock()

		return bound.attempt == nil
	}, 5*time.Second, 10*time.Millisecond)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		return conn.isClosed()
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(2), channelBindAttempts.Load())

	select {
	case <-deallocatedCh:
	case <-time.After(5 * time.Second):
		assert.Fail(t, "timed out waiting for deallocation callback")
	}

	_, err := conn.WriteTo([]byte("still closed"), peerAddr)
	var turnErr *stun.TurnError
	require.ErrorAs(t, err, &turnErr)
	assert.Equal(t, stun.CodeBadRequest, turnErr.ErrorCodeAttr.Code)
}

func TestUDPConnChannelBindBadRequestAfterLostRefreshKeepsBinding(t *testing.T) {
	peerAddr := netip.MustParseAddrPort("127.0.0.1:1234")
	var channelBindAttempts atomic.Int32

	script := &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			switch msg.Type.Method {
			case stun.MethodChannelBind:
				if channelBindAttempts.Add(1) == 1 {
					return nil, newTimeoutError("channel bind timeout")
				}

				return channelBindBadRequestResponse(), nil
			default:
				return nil, errFake
			}
		},
	}
	conn := newTestConn(t, script)

	bound := requireBinding(t, conn.bindingMgr, peerAddr)
	staleRefreshedAt := time.Now().Add(-(defaultBindingRefreshInterval + time.Minute))
	confirmBindingAt(t, bound, staleRefreshedAt)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		bound.muBind.Lock()
		defer bound.muBind.Unlock()

		return bound.attempt == nil
	}, 5*time.Second, 10*time.Millisecond)
	final, err := bound.preparationAccess(time.Now())
	require.True(t, final)
	require.NoError(t, err)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		bound.muBind.Lock()
		defer bound.muBind.Unlock()

		return channelBindAttempts.Load() == 2 && bound.attempt == nil
	}, 5*time.Second, 10*time.Millisecond)
	_, err = bound.preparationAccess(staleRefreshedAt.Add(channelBindingLifetime))
	require.ErrorIs(t, err, ErrChannelBindingExpired,
		"recovered 400 must not advance confirmation time")
	assert.False(t, conn.isClosed())
}

func TestUDPConnChannelBindBadRequestRefreshKeepsBinding(t *testing.T) {
	staleRefreshedAt := time.Now().Add(-(defaultBindingRefreshInterval + time.Minute))
	var channelBindAttempts atomic.Int32
	conn := newTestConn(t, &testConnScript{
		performTransaction: func(msg *stun.Message) (*stun.Message, error) {
			channelBindAttempts.Add(1)

			return channelBindBadRequestResponse(), nil
		},
	})
	bound := requireBinding(t, conn.bindingMgr, netip.MustParseAddrPort("127.0.0.1:1234"))
	confirmBindingAt(t, bound, staleRefreshedAt)

	conn.maybeBind(bound)
	assert.Eventually(t, func() bool {
		bound.muBind.Lock()
		defer bound.muBind.Unlock()

		return channelBindAttempts.Load() == 1 && bound.attempt == nil
	}, 5*time.Second, 10*time.Millisecond)
	conn.maybeBind(bound)
	assert.Eventually(t, func() bool { return channelBindAttempts.Load() == 2 }, 5*time.Second, 10*time.Millisecond)
	assert.False(t, conn.isClosed())
}

func TestUDPConnWriteTo(t *testing.T) {
	script := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return nil, errFake
		},
		writeTo: func(data []byte) (int, error) {
			return len(data), nil
		},
	}

	addr := netip.MustParseAddrPort("127.0.0.1:1234")

	conn := newTestConn(t, script)

	binding := requireBinding(t, conn.bindingMgr, addr)
	confirmBindingAt(t, binding, time.Now())
	final, err := binding.preparationAccess(time.Now())
	require.True(t, final)
	require.NoError(t, err)

	buf := []byte("Hello")
	n, err := conn.WriteTo(buf, addr)
	require.NoError(t, err)
	assert.Equal(t, len(buf), n, "WriteTo reports the payload length, not the ChannelData frame length")
}

func TestUDPConnBindTransactionFailureRetainsChannelNumber(t *testing.T) {
	addr := netip.MustParseAddrPort("127.0.0.1:9999")
	script := &testConnScript{
		performTransaction: func(*stun.Message) (*stun.Message, error) {
			return nil, errFake
		},
		writeTo: func(data []byte) (int, error) {
			return len(data), nil
		},
	}
	conn := newTestConn(t, script)
	bound := requireBinding(t, conn.bindingMgr, addr)
	originalCh := bound.number

	// A failed bind attempt should not remove the binding: the same peer keeps
	// its channel number, and a write (which fails, unprepared) does not
	// disturb it.
	_, err := conn.bind(bound)
	require.ErrorIs(t, err, errFake)

	_, err = conn.WriteTo([]byte("hi"), addr)
	require.ErrorIs(t, err, ErrNotPrepared)

	b2, ok := conn.bindingMgr.findByAddr(addr)
	assert.True(t, ok)
	assert.Equal(t, originalCh, b2.number)
}

func TestUDPConnBindingCompletionOrdersWithClose(t *testing.T) {
	t0 := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.UTC)
	bound := &binding{}
	token, _, started := bound.beginAttempt(t0, defaultBindingRefreshInterval)
	require.True(t, started)
	conn := &UDPConn{closeCh: make(chan struct{})}
	sealCause := errors.New("self-seal won") //nolint:err113 // Test-local cause.

	conn.closeMutex.Lock()
	result := make(chan struct {
		applied bool
		err     error
	}, 1)
	go func() {
		applied, err := conn.completeBindingAttempt(bound, token, bindingAttemptConfirmed, nil, t0)
		result <- struct {
			applied bool
			err     error
		}{applied: applied, err: err}
	}()
	conn.terminalCause = sealCause
	close(conn.closeCh)
	conn.closeMutex.Unlock()

	got := <-result
	assert.False(t, got.applied)
	require.ErrorIs(t, got.err, net.ErrClosed)
	require.ErrorIs(t, got.err, sealCause)
	final, err := bound.preparationAccess(t0)
	assert.False(t, final, "close-winning completion must not create readiness")
	assert.NoError(t, err)
}

func TestUDPConnBindingAttemptResultOwnership(t *testing.T) {
	t0 := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.UTC)

	t.Run("permanent cause lives only in readiness", func(t *testing.T) {
		bound := &binding{}
		token, class, started := bound.beginAttempt(t0, defaultBindingRefreshInterval)
		require.True(t, started)
		conn := &UDPConn{closeCh: make(chan struct{})}
		cause := fmt.Errorf("permanent: %w", errCannotBindChannel)

		allowPrior, attemptResult := conn.resolveBindError(bound, token, class, cause)
		require.NoError(t, attemptResult, "attempt coordination must not duplicate a durable cause")
		assert.False(t, allowPrior)
		final, readinessErr := bound.preparationAccess(t0)
		assert.True(t, final)
		assert.ErrorIs(t, readinessErr, cause)
	})

	t.Run("uncertainty remains attempt-local", func(t *testing.T) {
		bound := &binding{}
		token, class, started := bound.beginAttempt(t0, defaultBindingRefreshInterval)
		require.True(t, started)
		conn := &UDPConn{closeCh: make(chan struct{})}
		cause := fmt.Errorf("%w: %w", errChannelBindTransactionFailed, errFake)

		allowPrior, attemptResult := conn.resolveBindError(bound, token, class, cause)
		require.ErrorIs(t, attemptResult, cause)
		assert.False(t, allowPrior)
		final, readinessErr := bound.preparationAccess(t0)
		assert.False(t, final)
		assert.NoError(t, readinessErr, "transient attempt results must not become durable readiness causes")
	})
}

func TestCreatePermissions(t *testing.T) {
	t.Run("CreatePermissions success", func(t *testing.T) {
		called := false
		script := &testConnScript{
			performTransaction: func(msg *stun.Message) (*stun.Message, error) {
				called = true
				// Simulate a successful response
				res := stun.New()
				res.Type = stun.NewType(stun.MethodCreatePermission, stun.ClassSuccessResponse)

				return res, nil
			},
		}
		conn := newTestConn(t, script)
		addr := netip.MustParseAddrPort("5.6.7.8:12345")
		_, err := conn.CreatePermissions(addr)
		require.NoError(t, err)
		assert.True(t, called)
	})

	t.Run("CreatePermissions error", func(t *testing.T) {
		script := &testConnScript{
			performTransaction: func(msg *stun.Message) (*stun.Message, error) {
				res := stun.New()
				res.Type = stun.NewType(stun.MethodCreatePermission, stun.ClassErrorResponse)
				code := stun.ErrorCodeAttribute{
					Code:   stun.CodeForbidden,
					Reason: []byte("Forbidden"),
				}
				_ = code.AddTo(res)

				return res, nil
			},
		}
		conn := newTestConn(t, script)
		addr := netip.MustParseAddrPort("5.6.7.8:12345")
		_, err := conn.CreatePermissions(addr)
		var turnErr *stun.TurnError
		require.Error(t, err)
		require.ErrorAs(t, err, &turnErr, "should return a TurnError")
		assert.Equal(t, stun.CodeForbidden, turnErr.ErrorCodeAttr.Code)
	})
}
