// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package proto

import (
	"testing"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvenPort(t *testing.T) {
	t.Run("String", func(t *testing.T) {
		p := EvenPort{}
		assert.Equal(t, "reserve: false", p.String())

		p.ReservePort = true
		assert.Equal(t, "reserve: true", p.String())
	})
	t.Run("decode reservation bit", func(t *testing.T) {
		// RFC 5766 section 14.6 reserves the low seven bits for future use.
		for value := range 256 {
			m := new(stun.Message)
			m.Add(stun.AttrEvenPort, []byte{byte(value)})
			var port EvenPort
			require.NoError(t, port.GetFrom(m))
			require.Equal(t, value >= 128, port.ReservePort, "EVEN-PORT %#02x", value)
		}
	})
	t.Run("reuse clears reservation", func(t *testing.T) {
		var port EvenPort
		set := new(stun.Message)
		set.Add(stun.AttrEvenPort, []byte{0x80})
		require.NoError(t, port.GetFrom(set))
		require.True(t, port.ReservePort)

		unset := new(stun.Message)
		unset.Add(stun.AttrEvenPort, []byte{0x00})
		require.NoError(t, port.GetFrom(unset))
		assert.False(t, port.ReservePort)
	})
	t.Run("False", func(t *testing.T) {
		m := new(stun.Message)
		p := EvenPort{
			ReservePort: false,
		}
		require.NoError(t, p.AddTo(m))
		value, err := m.Get(stun.AttrEvenPort)
		require.NoError(t, err)
		assert.Equal(t, []byte{0x00}, value)

		m.WriteHeader()
		decoded := new(stun.Message)
		_, err = decoded.Write(m.Raw)
		require.NoError(t, err)

		var port EvenPort
		require.NoError(t, port.GetFrom(decoded))
		assert.Equal(t, p, port)
	})
	t.Run("AddTo", func(t *testing.T) {
		m := new(stun.Message)
		evenPortAttr := EvenPort{
			ReservePort: true,
		}
		require.NoError(t, evenPortAttr.AddTo(m))
		value, err := m.Get(stun.AttrEvenPort)
		require.NoError(t, err)
		assert.Equal(t, []byte{0x80}, value)

		m.WriteHeader()
		t.Run("GetFrom", func(t *testing.T) {
			decoded := new(stun.Message)
			_, err := decoded.Write(m.Raw)
			require.NoError(t, err)

			port := EvenPort{}
			assert.NoError(t, port.GetFrom(decoded))
			assert.Equalf(t, evenPortAttr, port, "Decoded %q, expected %q", port.String(), evenPortAttr.String())

			allocated := wasAllocs(func() {
				assert.NoError(t, port.GetFrom(decoded))
			})
			assert.False(t, allocated)

			t.Run("HandleErr", func(t *testing.T) {
				m := new(stun.Message)
				var handle EvenPort
				require.ErrorIs(t, handle.GetFrom(m), stun.ErrAttributeNotFound)

				m.Add(stun.AttrEvenPort, []byte{1, 2, 3})
				assert.True(t, stun.IsAttrSizeInvalid(handle.GetFrom(m)))
			})
		})
	})
}
