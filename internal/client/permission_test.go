// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPermissionMap(t *testing.T) {
	addr := netip.MustParseAddrPort("1.2.3.4:5000")
	t.Run("two ports share one attempt and keep the first address", func(t *testing.T) {
		pm := newPermissionMap()
		perm, attempt, fresh := pm.beginOrJoin(addr)
		require.True(t, fresh)
		other, joined, fresh := pm.beginOrJoin(netip.MustParseAddrPort("1.2.3.4:6000"))
		require.False(t, fresh)
		assert.Same(t, perm, other)
		assert.Same(t, attempt, joined)
		assert.Equal(t, []netip.AddrPort{addr}, pm.addrs())

		perm.resolve(nil)
		<-joined.done
		require.NoError(t, joined.result())
		_, ready, fresh := pm.beginOrJoin(addr)
		assert.Nil(t, ready)
		assert.False(t, fresh)
	})

	t.Run("a retained failure cannot elect another runner", func(t *testing.T) {
		pm := newPermissionMap()
		perm, attempt, fresh := pm.beginOrJoin(addr)
		require.True(t, fresh)
		perm.resolve(errFake)
		_, joined, fresh := pm.beginOrJoin(addr)
		require.False(t, fresh)
		require.Same(t, attempt, joined)
		<-joined.done
		require.ErrorIs(t, joined.result(), errFake)
	})

	t.Run("removal requires current identity", func(t *testing.T) {
		pm := newPermissionMap()
		other := netip.MustParseAddrPort("5.6.7.8:8888")
		first, _, _ := pm.beginOrJoin(addr)
		second, _, _ := pm.beginOrJoin(other)
		assert.NotSame(t, first, second)
		pm.remove(first)
		assert.Equal(t, []netip.AddrPort{other}, pm.addrs())
		replacement, _, fresh := pm.beginOrJoin(addr)
		require.True(t, fresh)
		require.NotSame(t, first, replacement)
		pm.remove(first)
		assert.ElementsMatch(t, []netip.AddrPort{addr, other}, pm.addrs())
		pm.remove(second)
		pm.remove(replacement)
		assert.Empty(t, pm.addrs())
	})
}
