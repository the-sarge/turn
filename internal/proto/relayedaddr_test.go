// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package proto

import (
	"net"
	"testing"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelayedAddress(t *testing.T) {
	// Simple tests because already tested in stun.
	a := RelayedAddress{
		IP:   net.IPv4(111, 11, 1, 2),
		Port: 333,
	}
	t.Run("String", func(t *testing.T) {
		assert.Equal(t, "111.11.1.2:333", a.String())
	})
	m := new(stun.Message)
	require.NoError(t, a.AddTo(m))

	m.WriteHeader()
	decoded := new(stun.Message)

	_, err := decoded.Write(m.Raw)
	require.NoError(t, err)
	require.True(t, decoded.Contains(stun.AttrXORRelayedAddress))

	var aGot RelayedAddress
	require.NoError(t, aGot.GetFrom(decoded))
	assert.True(t, a.IP.Equal(aGot.IP), "got IP %v, want %v", aGot.IP, a.IP)
	assert.Equal(t, a.Port, aGot.Port)
}
