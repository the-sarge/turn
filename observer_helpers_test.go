// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turn

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/require"
)

// observerConn is a caller-owned socket standing in for the silent-server
// pattern: writes reach a server that never responds on its own, driving the
// real transaction/retransmission machinery deterministically. It records
// outbound datagrams and counts the deadline and close calls that the fork
// must never make on a caller-owned socket. An optional gate blocks the Nth
// and later writes, modeling a retransmit write stuck in caller-socket I/O.
type observerConn struct {
	deadlineCalls  atomic.Int32
	closeCalls     atomic.Int32
	admittedWrites atomic.Int32 // Write entry, before gating or recording.
	localAddr      net.Addr
	blockFrom      int32         // 1-based write ordinal at which writes block; 0 = never
	gate           chan struct{} // Closed to release blocked writes
	blocked        chan struct{} // Signaled once a write is blocked on the gate

	mu     sync.Mutex
	writes []recordedWrite
}

type recordedWrite struct {
	raw         []byte
	destination string
}

func newObserverConn() *observerConn {
	return &observerConn{
		localAddr: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5555},
		gate:      make(chan struct{}),
		blocked:   make(chan struct{}),
	}
}

// Start blocking at the given write. Release on early exits as well as
// at the explicit test checkpoint, before joining callers or the client.
func (o *observerConn) blockWrites(from int32) func() {
	o.blockFrom = from

	return sync.OnceFunc(func() { close(o.gate) })
}

func (o *observerConn) WriteTo(p []byte, to net.Addr) (int, error) {
	n := o.admittedWrites.Add(1)
	if o.blockFrom > 0 && n >= o.blockFrom {
		if n == o.blockFrom {
			close(o.blocked)
		}
		<-o.gate
	}
	o.mu.Lock()
	o.writes = append(o.writes, recordedWrite{raw: append([]byte(nil), p...), destination: to.String()})
	o.mu.Unlock()

	return len(p), nil
}

// recordedCount observes entries only after both bytes and destination are stored.
// Entries are append-only, so an observed index remains available to readers.
func (o *observerConn) recordedCount() int32 {
	o.mu.Lock()
	defer o.mu.Unlock()

	return int32(len(o.writes)) //nolint:gosec // Test recordings are bounded well below int32 capacity.
}

func (o *observerConn) record(i int) recordedWrite {
	o.mu.Lock()
	defer o.mu.Unlock()
	w := o.writes[i]
	w.raw = append([]byte(nil), w.raw...)

	return w
}

func (o *observerConn) write(i int) []byte {
	return o.record(i).raw
}

// Each script follows completed writes, including retries from earlier phases.
type requestReader struct {
	conn     *observerConn
	position int32
	known    map[[stun.TransactionIDSize]byte]int
}

func newRequestReader(conn *observerConn) *requestReader {
	return &requestReader{conn: conn, known: make(map[[stun.TransactionIDSize]byte]int)}
}

func (r *requestReader) next(limit int32, want *stun.MessageType) (recordedWrite, bool, error) {
	for r.position < limit {
		w := r.conn.record(int(r.position))
		r.position++
		msg := &stun.Message{Raw: w.raw}
		if err := msg.Decode(); err != nil {
			return w, false, fmt.Errorf("decode write %d: %w", r.position, err)
		}
		if i, ok := r.known[msg.TransactionID]; ok {
			prev := r.conn.record(i)
			if prev.destination != w.destination || !bytes.Equal(prev.raw, w.raw) {
				return w, false, fmt.Errorf("write %d changed retry of write %d", r.position, i+1)
			}
			continue
		}
		if want == nil {
			return w, false, fmt.Errorf("unexpected %s at write %d after last request", msg.Type, r.position)
		}
		if msg.Type != *want {
			return w, false, fmt.Errorf("write %d: expected %s, got %s", r.position, *want, msg.Type)
		}
		r.known[msg.TransactionID] = int(r.position - 1)

		return w, true, nil
	}

	return recordedWrite{}, false, nil
}

func (r *requestReader) await(t *testing.T, method stun.Method) recordedWrite {
	t.Helper()

	want := stun.NewType(method, stun.ClassRequest)
	var w recordedWrite
	var err error
	require.Eventually(t, func() bool {
		var found bool
		w, found, err = r.next(r.conn.recordedCount(), &want)

		return found || err != nil
	}, 5*time.Second, time.Millisecond, "missing %s request", method)
	require.NoError(t, err)

	return w
}

// finish checks only entries already recorded at the script checkpoint.
func (r *requestReader) finish() error {
	_, _, err := r.next(r.conn.recordedCount(), nil)

	return err
}

func (o *observerConn) ReadFrom([]byte) (int, net.Addr, error) {
	select {} // The tests feed inbound datagrams through HandleInbound directly.
}

func (o *observerConn) Close() error {
	o.closeCalls.Add(1)

	return nil
}

func (o *observerConn) LocalAddr() net.Addr {
	return o.localAddr
}

func (o *observerConn) SetDeadline(time.Time) error {
	o.deadlineCalls.Add(1)

	return nil
}

func (o *observerConn) SetReadDeadline(time.Time) error {
	o.deadlineCalls.Add(1)

	return nil
}

func (o *observerConn) SetWriteDeadline(time.Time) error {
	o.deadlineCalls.Add(1)

	return nil
}

func testServerAddrPort() netip.AddrPort {
	return netip.MustParseAddrPort("127.0.0.1:3478")
}

const observerRTO = 25 * time.Millisecond

func newObservedClient(t *testing.T, conn *observerConn) *Client {
	t.Helper()

	cl, err := NewClient(&ClientConfig{
		Conn:     conn,
		Server:   testServerAddrPort(),
		Username: testUsername,
		Password: testPassword,
		RTO:      observerRTO,
	})
	require.NoError(t, err)
	t.Cleanup(cl.Close)

	return cl
}

func testServerNetAddr() net.Addr {
	return net.UDPAddrFromAddrPort(testServerAddrPort())
}

// transactionID extracts the transaction ID from a recorded request datagram.
func transactionID(t *testing.T, raw []byte) [stun.TransactionIDSize]byte {
	t.Helper()

	msg := &stun.Message{Raw: append([]byte(nil), raw...)}
	require.NoError(t, msg.Decode())

	return msg.TransactionID
}

// unauthorizedResponse builds the 401 challenge for the recorded
// unauthenticated Allocate request, carrying the nonce and realm the client
// needs for its authenticated attempt.
func unauthorizedResponse(t *testing.T, req []byte) []byte {
	t.Helper()

	nonce := stun.NewNonce("test-nonce")
	realm := stun.NewRealm("test-realm")
	msg, err := stun.Build(
		stun.NewTransactionIDSetter(transactionID(t, req)),
		stun.NewType(stun.MethodAllocate, stun.ClassErrorResponse),
		stun.ErrorCodeAttribute{Code: stun.CodeUnauthorized, Reason: []byte("Unauthorized")},
		&nonce,
		&realm,
	)
	require.NoError(t, err)

	return msg.Raw
}

// awaitWrite waits until the observer has recorded at least n writes and
// returns the raw datagram at index n-1.
func awaitWrite(t *testing.T, conn *observerConn, n int32) []byte {
	t.Helper()

	require.Eventually(t, func() bool {
		return conn.recordedCount() >= n
	}, 5*time.Second, 5*time.Millisecond, "request %d never left the socket", n)

	return conn.write(int(n - 1))
}

type allocateResult struct {
	alloc *Allocation
	err   error
}

func startObservedAllocate(cl *Client, ctx context.Context) <-chan allocateResult {
	result := make(chan allocateResult, 1)
	go func() {
		defer close(result)
		alloc, err := cl.Allocate(ctx)
		result <- allocateResult{alloc: alloc, err: err}
	}()

	return result
}
