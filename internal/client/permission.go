// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"net/netip"
	"sync"
)

// A permission has one attempt for its entire membership. A retry after
// final failure needs a new entry, never a restart on a retained pointer.
type permission struct {
	addr     netip.AddrPort
	mu       sync.Mutex
	attempt  permissionAttempt
	resolved bool
}

// permissionAttempt owns one generation's immutable completion result. A read
// after done closes observes the result published by resolve.
type permissionAttempt struct {
	done chan struct{}
	err  error
}

func (a *permissionAttempt) result() error {
	return a.err
}

// join returns nil only for a permitted peer. A seal can leave a failed
// member in the map, in which case callers share its completed result.
func (p *permission) join() *permissionAttempt {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.resolved && p.attempt.err == nil {
		return nil
	}

	return &p.attempt
}

// resolve publishes the immutable result before waking every joined caller.
func (p *permission) resolve(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.resolved {
		return
	}
	p.resolved = true
	p.attempt.err = err
	close(p.attempt.done)
}

// Thread-safe permission map. TURN permissions are per peer IP, so the map is
// keyed by the canonical netip.Addr alone: peers that differ only by port
// share one permission, exactly as the previous IP-string fingerprint key did.
type permissionMap struct {
	permMap map[netip.Addr]*permission
	mutex   sync.RWMutex
}

// beginOrJoin elects a runner only when inserting a new member. Selection
// and join are indivisible with respect to removal. Lock membership before
// permission state and release both before worker admission or waiting.
func (m *permissionMap) beginOrJoin(addr netip.AddrPort) (perm *permission, attempt *permissionAttempt, fresh bool) {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	key := addr.Addr()
	if p := m.permMap[key]; p != nil {
		return p, p.join(), false
	}

	p := &permission{addr: addr, attempt: permissionAttempt{done: make(chan struct{})}}
	m.permMap[key] = p

	return p, &p.attempt, true
}

func (m *permissionMap) remove(p *permission) {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	key := p.addr.Addr()
	if m.permMap[key] == p {
		delete(m.permMap, key)
	}
}

func (m *permissionMap) addrs() []netip.AddrPort {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	addrs := []netip.AddrPort{}
	for _, p := range m.permMap {
		addrs = append(addrs, p.addr)
	}

	return addrs
}

func newPermissionMap() *permissionMap {
	return &permissionMap{
		permMap: map[netip.Addr]*permission{},
	}
}
