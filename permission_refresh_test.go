// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turn

import (
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
)

// Feed signed responses back through the real inbound path. The observer
// retains each datagram independently of the response for wire assertions.
type permissionSocket struct {
	*observerConn
	client *Client
	relay  netip.Addr
	key    stun.MessageIntegrity
}

func (s *permissionSocket) WriteTo(raw []byte, to net.Addr) (int, error) {
	n, err := s.observerConn.WriteTo(raw, to)
	if err != nil {
		return n, err
	}
	msg := &stun.Message{Raw: raw}
	if err = msg.Decode(); err != nil {
		return 0, err
	}
	attrs := []stun.Setter{stun.NewTransactionIDSetter(msg.TransactionID)}
	if !msg.Contains(stun.AttrMessageIntegrity) {
		attrs = append(attrs, stun.NewType(stun.MethodAllocate, stun.ClassErrorResponse),
			stun.ErrorCodeAttribute{Code: stun.CodeUnauthorized}, stun.NewRealm("turntest.local"), stun.NewNonce(strings.Repeat("n", 32)))
	} else {
		attrs = append(attrs, stun.NewType(msg.Type.Method, stun.ClassSuccessResponse))
		if msg.Type.Method == stun.MethodAllocate {
			attrs = append(attrs, proto.RelayedAddress{IP: net.IP(s.relay.AsSlice()), Port: 5000}, proto.Lifetime{Duration: time.Hour})
		}
		attrs = append(attrs, s.key)
	}
	return n, s.client.HandleInbound(stun.MustBuild(attrs...).Raw, to)
}

func TestPermissionRefreshTransportFamilies(t *testing.T) {
	for _, tc := range []struct {
		name, server, relay, peer, wrong string
		count                            int
		sizes                            []int
	}{
		{"v4-v4", "192.0.2.1:3478", "192.0.2.2", "198.51.100.1", "2001:db8::1", 36, []int{536, 128}},
		{"v4-v6", "192.0.2.1:3478", "2001:db8::2", "2001:db8:1::1", "198.51.100.1", 18, []int{524, 140}},
		{"v6-v4", "[2001:db8::1]:3478", "192.0.2.2", "198.51.100.1", "2001:db8::1", 93, []int{1220, 128}},
		{"v6-v6", "[2001:db8::1]:3478", "2001:db8::2", "2001:db8:1::1", "198.51.100.1", 47, []int{1220, 140}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sock := &permissionSocket{observerConn: newObserverConn(), relay: netip.MustParseAddr(tc.relay), key: stun.NewLongTermIntegrity("user", "turntest.local", testPassword)}
				sock.localAddr = net.UDPAddrFromAddrPort(netip.AddrPortFrom(sock.relay, 5555))
				cl, err := NewClient(&ClientConfig{Server: netip.MustParseAddrPort(tc.server), Conn: sock, Username: "user", Password: testPassword, PermissionRefreshInterval: time.Second})
				require.NoError(t, err)
				sock.client = cl
				defer cl.Close()
				a, err := cl.Allocate(t.Context())
				require.NoError(t, err)
				defer func() { _ = a.Close() }()
				before := sock.recordedCount()
				require.ErrorIs(t, a.PreparePeer(t.Context(), netip.AddrPortFrom(netip.MustParseAddr(tc.wrong), 5500)), errPeerFamilyMismatch)
				require.Equal(t, before, sock.recordedCount())
				ip := netip.MustParseAddr(tc.peer)
				var want []netip.Addr
				for range tc.count {
					require.NoError(t, a.PreparePeer(t.Context(), netip.AddrPortFrom(ip, 5500)))
					want = append(want, ip)
					ip = ip.Next()
				}
				// The only timer due is permission refresh. Wait for the synchronous
				// responder and the timer to settle before checking the complete pass.
				for range 2 {
					first := int(sock.recordedCount())
					time.Sleep(time.Second)
					synctest.Wait()
					require.Equal(t, first+len(tc.sizes), int(sock.recordedCount()))
					var got []netip.Addr
					for i, size := range tc.sizes {
						m := &stun.Message{Raw: sock.write(first + i)}
						require.Len(t, m.Raw, size)
						require.NoError(t, m.Decode())
						require.Equal(t, stun.MethodCreatePermission, m.Type.Method)
						require.NoError(t, sock.key.Check(m))
						require.NoError(t, stun.Fingerprint.Check(m))
						require.NoError(t, m.ForEach(stun.AttrXORPeerAddress, func(m *stun.Message) error {
							var p proto.PeerAddress
							if err := p.GetFrom(m); err != nil {
								return err
							}
							ip, ok := netip.AddrFromSlice(p.IP)
							require.True(t, ok)
							got = append(got, ip.Unmap())
							return nil
						}))
					}
					require.Equal(t, want, got)
				}
			})
		})
	}
}
