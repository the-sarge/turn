// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
)

func permissionConfig(script *testConnScript) *AllocationConfig {
	cfg := testAllocationConfig(script)
	cfg.Realm = stun.NewRealm("turntest.local")
	cfg.Nonce = stun.NewNonce(strings.Repeat("a", 32))
	return cfg
}

func TestPermissionCredentialBoundary(t *testing.T) {
	for _, n := range []int{420, 421} {
		var methods []stun.Method
		cfg := permissionConfig(&testConnScript{performTransaction: func(m *stun.Message) (*stun.Message, error) {
			methods = append(methods, m.Type.Method)
			return stun.MustBuild(stun.NewType(m.Type.Method, stun.ClassSuccessResponse)), nil
		}})
		cfg.Username = stun.NewUsername(strings.Repeat("u", n))
		conn := NewUDPConn(cfg, func() {})
		t.Cleanup(func() { _ = conn.Close() })
		err := conn.PreparePeer(t.Context(), netip.MustParseAddrPort("192.0.2.1:1234"))
		if n == 420 {
			require.NoError(t, err)
			require.Equal(t, []stun.Method{stun.MethodCreatePermission, stun.MethodChannelBind}, methods)
		} else {
			require.ErrorIs(t, err, errPermissionRequestSize)
			require.Empty(t, methods)
			require.Empty(t, conn.permMap.addrs())
		}
	}
}

// Drive the real registry with signed replies. Recording starts only after
// preparation, and each test controls a single timer callback at a time.
type refreshServer struct {
	conn        *UDPConn
	script      *testConnScript
	requests    []*stun.Message
	sendErr     error
	missingCode bool
	drop        bool
	delay       time.Duration
	respond     func(*stun.Message, int) (stun.ErrorCode, string)
}

func refreshPeer(i int) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, byte((i >> 8) & 255), byte(i & 255)}), 5500)
}

func newRefreshServer(t *testing.T, n int) *refreshServer {
	t.Helper()

	return timedRefreshServer(t, n, 0)
}

func timedRefreshServer(t *testing.T, n int, interval time.Duration) *refreshServer {
	t.Helper()
	s := &refreshServer{script: &testConnScript{}}
	cfg := permissionConfig(s.script)
	cfg.PermissionRefreshInterval = interval
	var registry *TransactionRegistry
	registry = NewTransactionRegistry(func(raw []byte) (int, error) {
		msg := &stun.Message{Raw: append([]byte(nil), raw...)}
		if err := msg.Decode(); err != nil {
			return 0, err
		}
		var code stun.ErrorCode
		var nonce string
		if msg.Type.Method == stun.MethodCreatePermission && s.respond != nil {
			s.requests = append(s.requests, msg)
			code, nonce = s.respond(msg, len(s.requests))
			if s.sendErr != nil {
				return 0, s.sendErr
			}
			if s.drop {
				return len(raw), nil
			}
		}
		class := stun.ClassSuccessResponse
		if code != 0 {
			class = stun.ClassErrorResponse
		}
		attrs := []stun.Setter{stun.NewTransactionIDSetter(msg.TransactionID), stun.NewType(msg.Type.Method, class)}
		if code != 0 && !s.missingCode {
			attrs = append(attrs, stun.ErrorCodeAttribute{Code: code})
		}
		if nonce != "" {
			attrs = append(attrs, cfg.Realm, stun.NewNonce(nonce))
		}
		response := stun.MustBuild(append(attrs, cfg.Integrity, stun.Fingerprint)...)
		if s.delay > 0 {
			time.AfterFunc(s.delay, func() { registry.Complete(response) })
		} else {
			registry.Complete(response)
		}
		return len(raw), nil
	}, 200*time.Millisecond)
	cfg.PerformTransaction = func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error) {
		return registry.Perform(msg, cfg.Integrity, sealed)
	}
	s.conn = NewUDPConn(cfg, registry.AbortCurrent)
	t.Cleanup(func() { _ = s.conn.Close(); registry.AbortCurrent() })
	for i := 1; i <= n; i++ {
		require.NoError(t, s.conn.awaitPermission(t.Context(), refreshPeer(i)))
	}
	s.respond = acceptRefresh
	return s
}

func acceptRefresh(*stun.Message, int) (stun.ErrorCode, string) { return 0, "" }

func refreshAddresses(t *testing.T, requests ...*stun.Message) []netip.AddrPort {
	t.Helper()
	var result []netip.AddrPort
	for _, msg := range requests {
		require.Less(t, len(msg.Raw), 548)
		require.Equal(t, len(msg.Raw)-20, int(msg.Length))
		require.NoError(t, msg.ForEach(stun.AttrXORPeerAddress, func(m *stun.Message) error {
			var p proto.PeerAddress
			if err := p.GetFrom(m); err != nil {
				return err
			}
			ip, ok := netip.AddrFromSlice(p.IP)
			require.True(t, ok)
			port := p.Port
			if port < 1 || port > 65535 {
				return fmt.Errorf("unexpected port %d", port)
			}
			result = append(result, netip.AddrPortFrom(ip.Unmap(), uint16(port)))
			return nil
		}))
	}
	return result
}

func TestPermissionRefreshCoverage(t *testing.T) {
	for _, n := range []int{0, 1, 35, 36, 5500} {
		s := newRefreshServer(t, n)
		s.conn.onRefreshTimers(timerIDRefreshPerms)
		require.Len(t, s.requests, (n+34)/35)
		got := refreshAddresses(t, s.requests...)
		require.Len(t, got, n)
		for i, peer := range got {
			require.Equal(t, refreshPeer(i+1), peer)
		}
	}
}

// A server rejects a whole CreatePermission if it refuses one address. A peer
// whose own request is still unanswered must not share a refresh with others.
func TestPermissionRefreshSurvivesRefusedPendingPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefreshServer(t, 0)
		c := s.conn
		prepared, refused := refreshPeer(1), refreshPeer(2)
		require.NoError(t, c.PreparePeer(t.Context(), prepared))
		s.requests = nil
		s.respond = func(msg *stun.Message, _ int) (stun.ErrorCode, string) {
			if slices.Contains(refreshAddresses(t, msg), refused) {
				return stun.CodeForbidden, ""
			}
			return 0, ""
		}

		// Delay the refusal so the refresh runs first. Stay under the
		// retransmission timeout, or the final check also sees a resent request.
		s.delay = 100 * time.Millisecond
		result := make(chan error, 1)
		go func() { result <- c.PreparePeer(t.Context(), refused) }()
		synctest.Wait()
		require.Len(t, s.requests, 1)
		require.Empty(t, result)
		s.delay = 0
		c.onRefreshTimers(timerIDRefreshPerms)

		var cause *stun.TurnError
		require.ErrorAs(t, <-result, &cause)
		assert.Equal(t, stun.CodeForbidden, cause.ErrorCodeAttr.Code)
		_, err := c.WriteTo([]byte("data"), prepared)
		assert.NoError(t, err, "another peer's refusal must not fail a prepared peer")
		assert.NoError(t, c.PreparePeer(t.Context(), prepared))
		assert.Equal(t, []netip.AddrPort{prepared}, refreshAddresses(t, s.requests[1:]...))
	})
}

func TestPermissionRefreshReselectsUnsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefreshServer(t, 36)
		c := s.conn
		drop, replace := pendingFailure(t, c, 37), pendingFailure(t, c, 38)
		replacement := netip.AddrPortFrom(refreshPeer(38).Addr(), 6600)
		s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
			if i == 1 {
				s.respond = func(*stun.Message, int) (stun.ErrorCode, string) { return stun.CodeForbidden, "" }
				drop()
				replace()
				s.respond = nil
				require.NoError(t, c.PreparePeer(t.Context(), replacement))
				s.respond = acceptRefresh
			}
			return 0, ""
		}
		c.onRefreshTimers(timerIDRefreshPerms)
		// Two foreground denials intervene between the two refresh transactions.
		require.Len(t, s.requests, 4)
		require.Equal(t, []netip.AddrPort{refreshPeer(36), replacement}, refreshAddresses(t, s.requests[3]))
	})
}

func TestPermissionRefreshNonce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		peers     int
		stale     []int
		nonceSize int
		counts    []int
		wantErr   error
	}{
		{"grow", 70, []int{2}, 44, []int{35, 35, 34, 1}, nil},
		{"rotate", 106, []int{3}, 32, []int{35, 35, 35, 35, 1}, nil},
		{"exhaust", 106, []int{2, 4, 6}, 32, []int{35, 35, 35, 35, 35, 1}, errTryAgain},
		{"unsendable", 70, []int{2}, 452, []int{35, 35}, errPermissionRequestSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRefreshServer(t, tc.peers)
			nonce := strings.Repeat("b", tc.nonceSize)
			s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
				if slices.Contains(tc.stale, i) {
					return stun.CodeStaleNonce, nonce
				}
				return 0, ""
			}
			require.NoError(t, s.conn.PreparePeer(t.Context(), refreshPeer(1)))
			s.conn.onRefreshTimers(timerIDRefreshPerms)
			require.False(t, s.conn.isClosed())
			_, err := s.conn.WriteTo([]byte("data"), refreshPeer(1))
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrPermissionRefreshFailed)
				require.ErrorIs(t, err, tc.wantErr)
				require.Zero(t, s.script.writeCount())
			}
			require.Len(t, s.requests, len(tc.counts))
			next := 1
			for i, msg := range s.requests {
				got := refreshAddresses(t, msg)
				require.Len(t, got, tc.counts[i])
				if i >= tc.stale[0] {
					var sent stun.Nonce
					require.NoError(t, sent.GetFrom(msg))
					require.Equal(t, nonce, string(sent))
				}
				for j, addr := range got {
					require.Equal(t, refreshPeer(next+j), addr)
				}
				if !slices.Contains(tc.stale, i+1) {
					next += len(got)
				}
			}
			if err == nil {
				require.Equal(t, tc.peers+1, next)
			}
		})
	}
}

func TestPermissionRefreshFailureScopeAndRotation(t *testing.T) {
	s := newRefreshServer(t, 71)
	c := s.conn
	// One prepared peer in each group, including the initially unsent tail.
	for _, i := range []int{1, 36, 71} {
		require.NoError(t, c.PreparePeer(t.Context(), refreshPeer(i)))
	}
	s.respond = func(msg *stun.Message, i int) (stun.ErrorCode, string) {
		if !slices.Contains(refreshAddresses(t, msg), refreshPeer(36)) {
			return 0, ""
		}
		if i == 2 {
			s.respond = nil
			require.NoError(t, c.PreparePeer(t.Context(), refreshPeer(72)))
			s.respond = acceptRefresh
		}
		return stun.CodeForbidden, ""
	}
	reject := s.respond
	checkFailed := func() {
		t.Helper()
		require.False(t, c.isClosed())
		for _, i := range []int{1, 36, 71, 72} {
			n, err := c.WriteTo([]byte("data"), refreshPeer(i))
			require.Zero(t, n)
			require.ErrorIs(t, err, ErrPermissionRefreshFailed)
			var cause *stun.TurnError
			require.ErrorAs(t, err, &cause)
			require.Equal(t, stun.CodeForbidden, cause.ErrorCodeAttr.Code)
		}
		require.Zero(t, s.script.writeCount())
		require.Len(t, c.permMap.addrs(), 72)
	}
	c.onRefreshTimers(timerIDRefreshPerms)
	require.Len(t, s.requests, 2)
	checkFailed()

	s.respond = reject
	c.onRefreshTimers(timerIDRefreshPerms)
	require.Len(t, s.requests, 4)
	require.Equal(t, refreshPeer(71), refreshAddresses(t, s.requests[2])[0])
	// The second failing group ends at 68 after wrapping through peers 71 and 72.
	s.respond = acceptRefresh
	for range 2 {
		s.requests = nil
		c.onRefreshTimers(timerIDRefreshPerms)
		got := refreshAddresses(t, s.requests...)
		require.Len(t, got, 72)
		for i, addr := range got {
			require.Equal(t, refreshPeer(1+(68+i)%72), addr)
		}
		checkFailed()
	}
}

// Pause an elected attempt until the test supplies its final rejection.
func pendingFailure(t *testing.T, c *UDPConn, i int) func() {
	t.Helper()
	peer := refreshPeer(i)
	p, a, fresh := c.permMap.beginOrJoin(peer)
	require.True(t, fresh)
	return func() {
		t.Helper()
		c.runPermissionAttempt(p, peer)
		<-a.done
		require.Error(t, a.result())
	}
}

func TestPermissionRefreshNonceReplacement(t *testing.T) {
	s := newRefreshServer(t, 35)
	c := s.conn
	retire := pendingFailure(t, c, 36)
	require.NoError(t, c.awaitPermission(t.Context(), refreshPeer(37)))
	s.requests = nil
	replacement := refreshPeer(36) // Even the same endpoint is a new membership.
	s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
		if i != 2 {
			return 0, ""
		}
		s.respond = func(*stun.Message, int) (stun.ErrorCode, string) { return stun.CodeForbidden, "" }
		retire()
		s.respond = nil
		require.NoError(t, c.PreparePeer(t.Context(), replacement))
		require.NoError(t, c.awaitPermission(t.Context(), refreshPeer(38)))
		s.respond = acceptRefresh
		return stun.CodeStaleNonce, "replacement"
	}
	c.onRefreshTimers(timerIDRefreshPerms)
	require.Len(t, s.requests, 4)
	require.Equal(t, []netip.AddrPort{refreshPeer(37)}, refreshAddresses(t, s.requests[1]))
	require.Equal(t, []netip.AddrPort{replacement, refreshPeer(37), refreshPeer(38)}, refreshAddresses(t, s.requests[3]))
}

// The pending peer sits at the 35-address boundary. Counting it would push out
// peer 36, and recording it as the last failure would start the next pass there.
func TestPermissionRefreshPendingPeerTakesNoRoomOrTurn(t *testing.T) {
	s := newRefreshServer(t, 34)
	c := s.conn
	pendingFailure(t, c, 35)
	s.respond = nil
	for _, i := range []int{36, 37} {
		require.NoError(t, c.awaitPermission(t.Context(), refreshPeer(i)))
	}
	s.respond = func(*stun.Message, int) (stun.ErrorCode, string) { return stun.CodeForbidden, "" }
	c.onRefreshTimers(timerIDRefreshPerms)
	require.Len(t, s.requests, 1)
	got := refreshAddresses(t, s.requests[0])
	require.Len(t, got, 35)
	require.NotContains(t, got, refreshPeer(35))
	require.Equal(t, refreshPeer(36), got[34])

	s.requests = nil
	s.respond = acceptRefresh
	c.onRefreshTimers(timerIDRefreshPerms)
	require.Len(t, s.requests, 2)
	got = refreshAddresses(t, s.requests...)
	require.Len(t, got, 36)
	require.Equal(t, refreshPeer(37), got[0])
	require.Equal(t, refreshPeer(1), got[1])
	require.Equal(t, refreshPeer(36), got[35])
}

func TestPermissionRefreshInterruption(t *testing.T) {
	for _, mode := range []string{"timeout", "abort", "seal"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newRefreshServer(t, 71)
				c := s.conn
				require.NoError(t, c.PreparePeer(t.Context(), refreshPeer(1)))
				s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
					if i == 2 {
						s.drop = true
						switch mode {
						case "abort":
							c.abortTransactions()
						case "seal":
							c.startClose(nil)
						}
					}
					return 0, ""
				}
				c.onRefreshTimers(timerIDRefreshPerms)
				if mode == "timeout" {
					require.Len(t, s.requests, 8)
					for _, retry := range s.requests[2:] {
						require.Equal(t, s.requests[1].Raw, retry.Raw)
					}
				} else {
					require.Len(t, s.requests, 2)
				}
				n, err := c.WriteTo([]byte("data"), refreshPeer(1))
				require.Zero(t, n)
				require.Zero(t, s.script.writeCount())
				if mode == "seal" {
					require.True(t, c.isClosed())
					require.ErrorIs(t, err, net.ErrClosed)
					bound, ok := c.bindingMgr.findByAddr(refreshPeer(1))
					require.True(t, ok)
					require.NoError(t, bound.writeAccess(time.Now()))
					return
				}
				require.False(t, c.isClosed())
				require.ErrorIs(t, err, ErrPermissionRefreshFailed)
				if mode == "timeout" {
					require.ErrorIs(t, err, ErrTransactionTimeout)
				} else {
					require.ErrorIs(t, err, errTransactionClosed)
				}
			})
		})
	}
}

func TestPermissionRefreshCadence(t *testing.T) {
	for _, interval := range []time.Duration{120 * time.Second, 300*time.Second - 100*time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			s := timedRefreshServer(t, 36, interval)
			s.delay = 100 * time.Millisecond
			start := time.Now()
			var sent []time.Duration
			s.respond = func(*stun.Message, int) (stun.ErrorCode, string) {
				sent = append(sent, time.Since(start))
				return 0, ""
			}
			require.NoError(t, s.conn.Activate(func() {}))
			time.Sleep(2 * (interval + 2*s.delay))
			synctest.Wait()
			require.NoError(t, s.conn.Close())
			require.Equal(t, []time.Duration{interval, interval + s.delay, 2*interval + 2*s.delay, 2*interval + 3*s.delay}, sent)
			for pass := 1; pass <= 2; pass++ {
				got := refreshAddresses(t, s.requests[2*pass-2:2*pass]...)
				require.Len(t, got, 36)
				for i, addr := range got {
					require.Equal(t, refreshPeer(i+1), addr)
				}
			}
		})
	}
}

func TestPermissionRefreshFinalCause(t *testing.T) {
	for _, tc := range []struct {
		name          string
		sendErr, want error
	}{
		{"previous challenge in socket error", fmt.Errorf("socket: %w", errTryAgain), nil},
		{"signed error without code", nil, stun.ErrAttributeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRefreshServer(t, 71)
			require.NoError(t, s.conn.PreparePeer(t.Context(), refreshPeer(1)))
			s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
				if i == 2 {
					s.sendErr = tc.sendErr
					s.missingCode = true
					return stun.CodeForbidden, ""
				}
				s.sendErr = nil
				return 0, ""
			}
			s.conn.onRefreshTimers(timerIDRefreshPerms)
			require.Len(t, s.requests, 2)
			_, err := s.conn.WriteTo([]byte("data"), refreshPeer(1))
			require.ErrorIs(t, err, ErrPermissionRefreshFailed)
			if tc.sendErr != nil {
				require.ErrorIs(t, err, tc.sendErr)
			} else {
				require.ErrorIs(t, err, tc.want)
			}
			s.conn.onRefreshTimers(timerIDRefreshPerms)
			require.Len(t, s.requests, 5)
			require.Equal(t, refreshPeer(71), refreshAddresses(t, s.requests[2])[0])
		})
	}
}

func TestPreparePeerDoesNotRetryWrappedSocketFailure(t *testing.T) {
	s := newRefreshServer(t, 0)
	failure := fmt.Errorf("socket: %w", errTryAgain)
	s.respond = func(_ *stun.Message, i int) (stun.ErrorCode, string) {
		s.sendErr = nil
		if i == 1 {
			s.sendErr = failure
		}

		return 0, ""
	}
	peer := refreshPeer(1)
	require.ErrorIs(t, s.conn.PreparePeer(t.Context(), peer), failure)
	require.Len(t, s.requests, 1)
	require.Empty(t, s.conn.permMap.addrs())
	require.NoError(t, s.conn.PreparePeer(t.Context(), peer))
	require.Len(t, s.requests, 2)
}
