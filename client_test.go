// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turn

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
	"github.com/the-sarge/turn/v5/turntest"
)

func TestNewClientRejectsNilConn(t *testing.T) {
	_, err := NewClient(&ClientConfig{
		Server: netip.MustParseAddrPort("192.0.2.1:3478"),
	})
	assert.ErrorIs(t, err, errNilConn)
}

func TestNewClientRejectsNonCanonicalServer(t *testing.T) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer conn.Close()

	mapped := netip.AddrPortFrom(netip.AddrFrom16([16]byte{10: 0xff, 11: 0xff, 12: 192, 13: 0, 14: 2, 15: 1}), 3478)
	for name, server := range map[string]netip.AddrPort{
		"zero value":       {},
		"IPv4-mapped IPv6": mapped,
		//nolint:goconst // Subtest label; a constant would break the table's literal names.
		"zero port":        netip.MustParseAddrPort("192.0.2.1:0"),
		"unspecified":      netip.MustParseAddrPort("0.0.0.0:3478"),
		"multicast":        netip.MustParseAddrPort("224.0.0.1:3478"),
		"zoned link-local": netip.MustParseAddrPort("[fe80::1%eth0]:3478"),
	} {
		t.Run(name, func(t *testing.T) {
			_, newErr := NewClient(&ClientConfig{Conn: conn, Server: server})
			assert.ErrorIs(t, newErr, errInvalidServer)
		})
	}

	c, err := NewClient(&ClientConfig{Conn: conn, Server: netip.MustParseAddrPort("192.0.2.1:3478")})
	require.NoError(t, err)
	c.Close()
}

func TestNewClientValidatesPermissionRefreshInterval(t *testing.T) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer conn.Close()

	server := netip.MustParseAddrPort("192.0.2.1:3478")

	// The exact wording every rejected interval must report, asserted as text
	// so the public message stays pinned independently of the sentinel.
	const wantIntervalText = "turn: PermissionRefreshInterval must be zero or a positive duration less than 5 minutes"

	tests := []struct {
		name     string
		conn     net.PacketConn
		server   netip.AddrPort
		interval time.Duration
		wantErr  error
		wantText string
	}{
		{
			name: "negative",
			conn: conn, server: server, interval: -time.Nanosecond,
			wantText: wantIntervalText,
		},
		{name: "zero", conn: conn, server: server},
		{name: "small positive", conn: conn, server: server, interval: time.Nanosecond},
		{name: "immediately below five minutes", conn: conn, server: server, interval: 5*time.Minute - 1},
		{
			name: "exactly five minutes",
			conn: conn, server: server, interval: 5 * time.Minute,
			wantText: wantIntervalText,
		},
		{
			name: "above five minutes",
			conn: conn, server: server, interval: 5*time.Minute + 1,
			wantText: wantIntervalText,
		},
		{
			name:   "nil connection takes precedence over invalid interval",
			server: server, interval: -time.Nanosecond, wantErr: errNilConn,
		},
		{
			name: "invalid server takes precedence over invalid interval",
			conn: conn, interval: -time.Nanosecond, wantErr: errInvalidServer,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, newErr := NewClient(&ClientConfig{
				Conn:                      tt.conn,
				Server:                    tt.server,
				PermissionRefreshInterval: tt.interval,
			})
			if tt.wantErr != nil {
				require.ErrorIs(t, newErr, tt.wantErr)
				assert.Nil(t, client)

				return
			}
			if tt.wantText != "" {
				require.EqualError(t, newErr, tt.wantText)
				assert.Nil(t, client)

				return
			}

			require.NoError(t, newErr)
			require.NotNil(t, client)
			client.Close()
		})
	}
}

// TestHandleInboundAdmitsOnlyServer proves the server-source admission owned by
// HandleInbound: a datagram whose canonical source is not the configured
// Server is ignored with a nil error and zero delivery, while a datagram from
// the Server (in any *net.UDPAddr spelling of it) is delivered.
func TestHandleInboundAdmitsOnlyServer(t *testing.T) {
	server := netip.MustParseAddrPort("192.0.2.1:3478")

	newClient := func(t *testing.T) (*Client, *observerConn) {
		t.Helper()
		conn := newObserverConn()

		c, err := NewClient(&ClientConfig{Conn: conn, Server: server, RTO: time.Hour})
		require.NoError(t, err)
		t.Cleanup(c.Close)

		return c, conn
	}

	// pendingResponse starts work through the Client's transaction seam and
	// returns the matching success plus the observable waiter result.
	pendingResponse := func(t *testing.T, c *Client, conn *observerConn) ([]byte, <-chan *stun.Message) {
		t.Helper()
		req := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewShortTermIntegrity(testPassword))
		res, err := stun.Build(
			stun.NewTransactionIDSetter(req.TransactionID),
			stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
			stun.NewShortTermIntegrity(testPassword),
		)
		require.NoError(t, err)

		waited := make(chan *stun.Message, 1)
		go func() {
			result, _ := c.transactions.Perform(req, stun.NewShortTermIntegrity(testPassword), nil)
			waited <- result
		}()
		awaitWrite(t, conn, 1)

		return res.Raw, waited
	}

	expectDelivered := func(t *testing.T, waited <-chan *stun.Message) {
		t.Helper()
		select {
		case res := <-waited:
			assert.NotNil(t, res)
		case <-time.After(time.Second):
			assert.Fail(t, "waiter was not woken by a delivered server response")
		}
	}

	expectIgnored := func(t *testing.T, waited <-chan *stun.Message) {
		t.Helper()
		select {
		case res := <-waited:
			assert.Failf(t, "waiter was woken by an ignored datagram", "res: %+v", res)
		case <-time.After(100 * time.Millisecond):
		}
	}

	t.Run("server source is delivered", func(t *testing.T) {
		c, conn := newClient(t)
		raw, waited := pendingResponse(t, c, conn)
		require.NoError(t, c.HandleInbound(raw, net.UDPAddrFromAddrPort(server)))
		expectDelivered(t, waited)
	})

	t.Run("IPv4-mapped 16-byte spelling of the server is delivered", func(t *testing.T) {
		c, conn := newClient(t)
		raw, waited := pendingResponse(t, c, conn)
		from := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3478} // 16-byte mapped form, as a dual-stack socket reports it
		require.Len(t, from.IP, net.IPv6len)
		require.NoError(t, c.HandleInbound(raw, from))
		expectDelivered(t, waited)
	})

	t.Run("other UDP source is ignored with zero delivery", func(t *testing.T) {
		c, conn := newClient(t)
		raw, waited := pendingResponse(t, c, conn)
		assert.NoError(t, c.HandleInbound(raw, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3479}))
		assert.NoError(t, c.HandleInbound(raw, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 3478}))
		expectIgnored(t, waited)
	})

	t.Run("non-UDP source is ignored with zero delivery", func(t *testing.T) {
		c, conn := newClient(t)
		raw, waited := pendingResponse(t, c, conn)
		assert.NoError(t, c.HandleInbound(raw, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3478}))
		assert.NoError(t, c.HandleInbound(raw, nil))
		expectIgnored(t, waited)
	})

	t.Run("non-protocol datagram: error from server, ignored from others", func(t *testing.T) {
		c, _ := newClient(t)
		junk := []byte("not stun, not channeldata")
		require.ErrorIs(t, c.HandleInbound(junk, net.UDPAddrFromAddrPort(server)), errUnexpectedServerDatagram)
		assert.NoError(t, c.HandleInbound(junk, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 3478}))
	})
}

func buildDataIndication(t *testing.T, payload []byte, peer netip.AddrPort) []byte {
	t.Helper()

	msg, err := stun.Build(
		stun.TransactionID,
		stun.NewType(stun.MethodData, stun.ClassIndication),
		proto.PeerAddress{IP: net.IP(peer.Addr().AsSlice()), Port: int(peer.Port())},
		proto.Data(payload),
	)
	require.NoError(t, err)

	return msg.Raw
}

func buildChannelData(payload []byte, channel proto.ChannelNumber) []byte {
	msg := &proto.ChannelData{Data: payload, Number: channel}
	msg.Encode()

	return msg.Raw
}

type allocationReadResult struct {
	n    int
	from netip.AddrPort
	err  error
	data []byte
}

func readAllocation(t *testing.T, allocation *Allocation, size int) allocationReadResult {
	t.Helper()

	resultCh := make(chan allocationReadResult, 1)
	go func() {
		buf := make([]byte, size)
		n, from, err := allocation.ReadFrom(buf)
		resultCh <- allocationReadResult{n: n, from: from, err: err, data: buf[:n]}
	}()

	select {
	case result := <-resultCh:
		return result
	case <-time.After(time.Second):
		require.Fail(t, "Allocation.ReadFrom did not observe decoded peer data")

		return allocationReadResult{}
	}
}

func prepareInboundChannel(t *testing.T, turnClient *Client, peer netip.AddrPort) (*Allocation, proto.ChannelNumber) {
	t.Helper()

	var channel proto.ChannelNumber
	var decodeErr error
	var firstBind sync.Once
	script := &scriptedAllocationScript{
		onDeallocated: func() { turnClient.setRelayedUDPConn(nil) },
		onChannelBind: func(msg *stun.Message) {
			// A later refresh must not replace the initial bind observation.
			firstBind.Do(func() { decodeErr = channel.GetFrom(msg) })
		},
	}
	allocation, conn := newScriptedAllocation(t, script)
	turnClient.setRelayedUDPConn(conn)
	require.NoError(t, allocation.PreparePeer(context.Background(), peer))
	require.NoError(t, decodeErr)
	require.True(t, channel.Valid(), "expected ChannelBind to supply a valid channel")

	return allocation, channel
}

func TestHandleInboundDeliversDecodedPeerDataThroughAllocation(t *testing.T) {
	t.Run("Data indication", func(t *testing.T) {
		server := netip.MustParseAddrPort("192.0.2.1:3478")
		peer := netip.MustParseAddrPort("198.51.100.10:5000")
		turnClient := &Client{server: server}
		script := &scriptedAllocationScript{
			onDeallocated: func() { turnClient.setRelayedUDPConn(nil) },
		}
		allocation, conn := newScriptedAllocation(t, script)
		turnClient.setRelayedUDPConn(conn)
		payload := []byte("indication payload")
		raw := buildDataIndication(t, payload, peer)

		require.NoError(t, turnClient.HandleInbound(raw, net.UDPAddrFromAddrPort(server)))
		for i := range raw {
			raw[i] = 0
		}

		result := readAllocation(t, allocation, len(payload))
		require.NoError(t, result.err)
		assert.Equal(t, len(payload), result.n)
		assert.Equal(t, peer, result.from)
		assert.Equal(t, []byte("indication payload"), result.data)
	})

	for _, tc := range []struct{ name, payload string }{
		{"ChannelData", "channel payload"},
		{"ChannelData with STUN magic cookie", "\x21\x12\xa4\x42abcdefghijkl"},
		// Padding brings this 13-byte payload and its header to STUN's 20-byte minimum.
		{"padded ChannelData with STUN magic cookie", "\x21\x12\xa4\x42abcdefghi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := netip.MustParseAddrPort("192.0.2.1:3478")
			peer := netip.MustParseAddrPort("198.51.100.10:5000")
			turnClient := &Client{server: server}
			allocation, channel := prepareInboundChannel(t, turnClient, peer)
			raw := buildChannelData([]byte(tc.payload), channel)

			require.NoError(t, turnClient.HandleInbound(raw, net.UDPAddrFromAddrPort(server)))
			clear(raw)

			result := readAllocation(t, allocation, len(tc.payload))
			require.NoError(t, result.err)
			assert.Equal(t, len(tc.payload), result.n)
			assert.Equal(t, peer, result.from)
			assert.Equal(t, []byte(tc.payload), result.data)
		})
	}
}

func TestHandleInboundLiveUnknownChannelReturnsExistingErrorWithoutDelivery(t *testing.T) {
	server := netip.MustParseAddrPort("192.0.2.1:3478")
	peer := netip.MustParseAddrPort("198.51.100.10:5000")
	turnClient := &Client{server: server}
	script := &scriptedAllocationScript{
		onDeallocated: func() { turnClient.setRelayedUDPConn(nil) },
	}
	allocation, conn := newScriptedAllocation(t, script)
	turnClient.setRelayedUDPConn(conn)
	unknown := proto.ChannelNumber(proto.MinChannelNumber)

	err := turnClient.HandleInbound(
		buildChannelData([]byte("unknown"), unknown),
		net.UDPAddrFromAddrPort(server),
	)

	require.ErrorIs(t, err, errChannelBindNotFound)
	require.EqualError(t, err, "turn: no binding found for channel: 16384")
	require.NoError(t, turnClient.HandleInbound(
		buildDataIndication(t, []byte("marker"), peer),
		net.UDPAddrFromAddrPort(server),
	))
	result := readAllocation(t, allocation, len("marker"))
	require.NoError(t, result.err)
	assert.Equal(t, []byte("marker"), result.data, "an unknown channel must not add a queue entry")
}

func TestHandleInboundSilentlyDiscardsDecodedPeerDataWithoutLiveAllocation(t *testing.T) {
	server := netip.MustParseAddrPort("192.0.2.1:3478")
	peer := netip.MustParseAddrPort("198.51.100.10:5000")
	turnClient := &Client{server: server}

	assert.NoError(t, turnClient.HandleInbound(
		buildDataIndication(t, []byte("indication"), peer),
		net.UDPAddrFromAddrPort(server),
	))
	assert.NoError(t, turnClient.HandleInbound(
		buildChannelData([]byte("channel"), proto.ChannelNumber(proto.MinChannelNumber)),
		net.UDPAddrFromAddrPort(server),
	))
}

func TestHandleInboundSilentlyDiscardsDecodedPeerDataThroughStaleSealedAllocation(t *testing.T) {
	server := netip.MustParseAddrPort("192.0.2.1:3478")
	peer := netip.MustParseAddrPort("198.51.100.10:5000")
	turnClient := &Client{server: server}
	_, channel := prepareInboundChannel(t, turnClient, peer)
	conn := turnClient.relayedUDPConn()
	require.NotNil(t, conn)
	require.NoError(t, conn.Close())
	turnClient.setRelayedUDPConn(conn)

	assert.NoError(t, turnClient.HandleInbound(
		buildDataIndication(t, []byte("indication"), peer),
		net.UDPAddrFromAddrPort(server),
	))
	assert.NoError(t, turnClient.HandleInbound(
		buildChannelData([]byte("known channel"), channel),
		net.UDPAddrFromAddrPort(server),
	))
	assert.NoError(t, turnClient.HandleInbound(
		buildChannelData([]byte("unknown channel"), channel+1),
		net.UDPAddrFromAddrPort(server),
	))
}

func TestClientCloseIsAnAbortCutNotATerminalState(t *testing.T) {
	conn := newObserverConn()
	cl := newObservedClient(t, conn)
	cl.Close()

	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewShortTermIntegrity(testPassword))
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		stun.NewShortTermIntegrity(testPassword),
	)
	type outcome struct {
		result *stun.Message
		err    error
	}
	resultCh := make(chan outcome, 1)
	go func() {
		result, err := cl.transactions.Perform(request, stun.NewShortTermIntegrity(testPassword), nil)
		resultCh <- outcome{result: result, err: err}
	}()
	awaitWrite(t, conn, 1)
	require.NoError(t, cl.HandleInbound(response.Raw, testServerNetAddr()))

	select {
	case got := <-resultCh:
		require.NoError(t, got.err)
		assert.NotNil(t, got.result)
	case <-time.After(time.Second):
		assert.Fail(t, "transaction begun after Client.Close did not complete")
	}
}

func TestClientCloseWinsBlockedInitialSendWithoutRearm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := newObserverConn()
		cl := newObservedClient(t, conn)
		release := conn.blockWrites(1)
		defer release()
		request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.NewShortTermIntegrity(testPassword))

		resultCh := make(chan error, 1)
		go func() {
			_, err := cl.transactions.Perform(request, stun.NewShortTermIntegrity(testPassword), nil)
			resultCh <- err
		}()
		select {
		case <-conn.blocked:
		case <-time.After(time.Second):
			require.Fail(t, "initial write did not block")
		}
		cl.Close()
		release()

		select {
		case err := <-resultCh:
			require.ErrorIs(t, err, net.ErrClosed)
		case <-time.After(time.Second):
			assert.Fail(t, "Client.Close did not wake the blocked begin caller")
		}
		time.Sleep(4 * observerRTO) // Cover the first two retry deadlines.
		synctest.Wait()
		assert.Equal(t, int32(1), conn.admittedWrites.Load(), "a closed initial send must not retry")
	})
}

// Create an allocation, and then invalidate the server's nonce.
// The subsequent PreparePeer on the allocation will cause a CreatePermission
// and ChannelBind which will be forced to handle a stale nonce response; the
// write that follows travels as ChannelData over the confirmed binding.
func TestClientNonceExpiration(t *testing.T) {
	server, err := turntest.New(turntest.Options{
		Realm:    "pion.ly",
		Username: testUsername,
		Password: testPassword,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })

	conn, err := net.ListenPacket("udp4", "0.0.0.0:0")
	require.NoError(t, err)
	t.Cleanup(func() { closeE2EResource(t, conn) })

	client, err := NewClient(&ClientConfig{
		Conn:     conn,
		Server:   server.Addr(),
		Username: testUsername,
		Password: testPassword,
	})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	startTestPump(t, client, conn)

	allocation, err := client.Allocate(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, allocation.Close()) })

	server.InjectStaleNonce()

	peer := netip.MustParseAddrPort("127.0.0.1:8080")
	require.NoError(t, allocation.PreparePeer(context.Background(), peer))
	_, err = allocation.WriteTo([]byte{0x00}, peer)
	assert.NoError(t, err)
}

// TestClientE2E is the ChannelData-path preservation gate, carried over from
// the removed upstream fixture and now run against turntest: after
// PreparePeer, every outbound relayed datagram travels as ChannelData over the
// confirmed binding, and inbound relayed datagrams are delivered to ReadFrom.
// ChannelBind also refreshes permission, so this test does not independently
// demonstrate CreatePermission refresh.
func TestClientE2E(t *testing.T) {
	allocation, clientConn, peerConn := newClientE2E(t)
	peer := netip.MustParseAddrPort(peerConn.LocalAddr().String())
	runDelivery := func(direction string, write func([]byte) error, read func([]byte) (int, error)) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		require.NoError(t, clientConn.SetWriteDeadline(deadline))
		require.NoError(t, peerConn.SetWriteDeadline(deadline))
		require.NoError(t, sendPackets(ctx, direction, write, read, func() {
			// Closing the caller-owned transport first also releases allocation workers
			// blocked in writes, so allocation.Close can join without hanging.
			closeE2EResource(t, clientConn)
			closeE2EResource(t, peerConn)
			closeE2EResource(t, allocation)
		}))
	}
	runDelivery("allocation to peer", func(p []byte) error {
		_, err := allocation.WriteTo(p, peer)
		return err
	}, func(p []byte) (int, error) {
		n, _, err := peerConn.ReadFrom(p)
		return n, err
	})
	relayedUDP := net.UDPAddrFromAddrPort(allocation.RelayedAddr())
	runDelivery("peer to allocation", func(p []byte) error {
		_, err := peerConn.WriteTo(p, relayedUDP)
		return err
	}, func(p []byte) (int, error) {
		n, _, err := allocation.ReadFrom(p)
		return n, err
	})
}
