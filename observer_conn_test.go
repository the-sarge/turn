// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

//go:build !js

package turn

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/the-sarge/turn/v5/internal/proto"
)

func TestAwaitWriteWaitsForRecording(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int32
	}{
		{name: "paused first write", n: 1},
		{name: "blocked second write", n: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				conn := newObserverConn()
				conn.blockFrom = tc.n
				to := testServerNetAddr()
				if tc.n == 2 {
					_, err := conn.WriteTo([]byte("first"), to)
					require.NoError(t, err)
				}

				payload := []byte("requested datagram")
				writeDone := make(chan struct{})
				go func() {
					defer close(writeDone)
					n, err := conn.WriteTo(payload, to)
					assert.NoError(t, err)
					assert.Equal(t, len(payload), n)
				}()
				<-conn.blocked // Admission has happened; recording cannot happen yet.

				// Fake time advances only while goroutines are blocked. The waiter
				// must survive several polling ticks before recording is released.
				go func() {
					time.Sleep(50 * time.Millisecond)
					close(conn.gate)
				}()
				defer func() { <-writeDone }()

				raw := awaitWrite(t, conn, tc.n)
				assert.Equal(t, []byte("requested datagram"), raw)
				assert.Equal(t, to.String(), conn.record(int(tc.n-1)).destination)
				<-writeDone
				payload[0] = 'X'
				assert.Equal(t, []byte("requested datagram"), conn.write(int(tc.n-1)),
					"recording owns its bytes after WriteTo returns")
				if len(raw) > 0 {
					raw[0] = 'Y'
					assert.Equal(t, []byte("requested datagram"), conn.write(int(tc.n-1)),
						"readers receive a copy of recorded bytes")
				}
			})
		})
	}
}

func TestObserverReaderWaitsForRecording(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := newObserverConn()
		conn.blockFrom = 4
		to := testServerNetAddr()
		allocate := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodAllocate, stun.ClassRequest))
		excluded := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodRefresh, stun.ClassRequest))
		wanted := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodRefresh, stun.ClassRequest))
		for _, msg := range []*stun.Message{allocate, excluded, excluded} {
			_, err := conn.WriteTo(msg.Raw, to)
			require.NoError(t, err)
		}

		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			_, err := conn.WriteTo(wanted.Raw, to)
			assert.NoError(t, err)
		}()
		<-conn.blocked
		go func() {
			time.Sleep(50 * time.Millisecond)
			close(conn.gate)
		}()
		defer func() { <-writeDone }()

		requests := newRequestReader(conn)
		require.Equal(t, allocate.Raw, requests.await(t, stun.MethodAllocate).raw)
		require.Equal(t, excluded.Raw, requests.await(t, stun.MethodRefresh).raw)
		require.NoError(t, requests.finish(), "blocked write is not yet recorded")
		got := requests.await(t, stun.MethodRefresh)
		assert.Equal(t, wanted.Raw, got.raw)
		assert.Equal(t, to.String(), got.destination)
	})
}

func TestObserverAuthenticatedDestinationAfterRetry(t *testing.T) {
	conn := newObserverConn()
	to := testServerNetAddr()
	anonymous := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodAllocate, stun.ClassRequest))
	for range 2 {
		_, err := conn.WriteTo(anonymous.Raw, to)
		require.NoError(t, err)
	}
	authenticated := stun.MustBuild(stun.TransactionID, anonymous.Type, stun.NewNonce("test-nonce"))
	other := fallbackLocalAddr("127.0.0.1:9999")
	_, err := conn.WriteTo(authenticated.Raw, other)
	require.NoError(t, err)

	requests := newRequestReader(conn)
	require.Equal(t, anonymous.Raw, requests.await(t, stun.MethodAllocate).raw)
	got := requests.await(t, stun.MethodAllocate)
	require.Equal(t, authenticated.Raw, got.raw)
	assert.Equal(t, other.String(), got.destination)
	assert.NotEqual(t, to.String(), got.destination, "authenticated request went to the wrong server")
}

func TestObserverScriptOrder(t *testing.T) {
	request := func(method stun.Method) *stun.Message {
		return stun.MustBuild(stun.TransactionID, stun.NewType(method, stun.ClassRequest))
	}
	release := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodRefresh, stun.ClassRequest), proto.Lifetime{})
	anonymous := request(stun.MethodAllocate)
	authenticated := stun.MustBuild(stun.TransactionID, anonymous.Type, stun.NewNonce("test-nonce"))
	permission := request(stun.MethodCreatePermission)
	bind := request(stun.MethodChannelBind)
	changed := stun.MustBuild(stun.NewTransactionIDSetter(bind.TransactionID), bind.Type, stun.NewNonce("changed"))
	response := stun.MustBuild(stun.TransactionID, stun.NewType(stun.MethodChannelBind, stun.ClassSuccessResponse))
	for _, tc := range []struct {
		name       string
		extra      []byte
		moved      bool
		beforeBind bool
		retryFirst bool
		wantError  string
	}{
		{name: "unchanged retry", extra: bind.Raw},
		{name: "new permission before bind", extra: request(stun.MethodCreatePermission).Raw, beforeBind: true, wantError: "expected"},
		{name: "response before bind", extra: response.Raw, beforeBind: true, wantError: "expected"},
		{name: "malformed suffix", extra: []byte("invalid"), wantError: "decode"},
		{name: "changed bytes", extra: changed.Raw, wantError: "changed"},
		{name: "changed destination", extra: bind.Raw, moved: true, wantError: "changed"},
		{name: "unexpected suffix after retry", retryFirst: true, extra: request(stun.MethodCreatePermission).Raw, wantError: "unexpected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newObserverConn()
			to := testServerNetAddr()
			write := func(raw []byte) {
				_, err := conn.WriteTo(raw, to)
				require.NoError(t, err)
			}
			for _, msg := range []*stun.Message{release, release, anonymous, release, authenticated, permission, permission} {
				write(msg.Raw)
			}
			if tc.beforeBind {
				write(tc.extra)
			}
			write(bind.Raw)
			if tc.retryFirst {
				write(bind.Raw)
			}
			if tc.moved {
				to = fallbackLocalAddr("127.0.0.1:9999")
			}
			if !tc.beforeBind {
				write(tc.extra)
			}
			r := newRequestReader(conn)
			for _, msg := range []*stun.Message{release, anonymous, authenticated, permission} {
				require.Equal(t, msg.Raw, r.await(t, msg.Type.Method).raw)
			}
			got, found, err := r.next(conn.recordedCount(), &bind.Type)
			if !tc.beforeBind {
				require.NoError(t, err)
				require.True(t, found)
				require.Equal(t, bind.Raw, got.raw)
				err = r.finish()
			}
			if tc.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantError)
			}
		})
	}
}
