// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"fmt"
	"time"

	"github.com/pion/stun/v3"

	"github.com/the-sarge/turn/v5/internal/proto"
)

// AllocationConfig is a set of configuration params used by NewUDPConn.
type AllocationConfig struct {
	// WriteTo sends data to the configured server on the client's base socket.
	WriteTo func(data []byte) (int, error)
	// PerformTransaction runs a STUN transaction against the configured server.
	PerformTransaction func(msg *stun.Message, sealed <-chan struct{}) (*stun.Message, error)
	// StartTransaction starts a fire-and-forget STUN transaction against the configured server.
	StartTransaction func(msg *stun.Message) error
	// OnDeallocated is called once de-allocation is complete.
	OnDeallocated func()

	Integrity                 stun.MessageIntegrity
	Nonce                     stun.Nonce
	Username                  stun.Username
	Realm                     stun.Realm
	Lifetime                  time.Duration
	PermissionRefreshInterval time.Duration
	BindingRefreshInterval    time.Duration
	BindingCheckInterval      time.Duration
}

// setNonceFromMsg updates the nonce from a 438 response carrying one. A 438
// without a NONCE leaves the stale nonce standing, so the retry loop exhausts
// and the failure reaches the caller's disposition as a value.
func (c *UDPConn) setNonceFromMsg(msg *stun.Message) {
	var nonce stun.Nonce
	if err := nonce.GetFrom(msg); err == nil {
		c.setNonce(nonce)
	}
}

func (c *UDPConn) buildRefresh(lifetime time.Duration) (*stun.Message, error) {
	msg, err := stun.Build(
		stun.TransactionID,
		stun.NewType(stun.MethodRefresh, stun.ClassRequest),
		proto.Lifetime{Duration: lifetime},
		c.username,
		c.realm,
		c.nonce(),
		c.integrity,
		stun.Fingerprint,
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errFailedToBuildRefreshRequest, err)
	}

	return msg, nil
}

func (c *UDPConn) refreshAllocation(lifetime time.Duration) (sealed bool, err error) {
	msg, err := c.buildRefresh(lifetime)
	if err != nil {
		return false, err
	}

	res, sealed, err := c.performTransaction(msg)
	if sealed {
		return true, err
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", errFailedToRefreshAllocation, err)
	}
	if res.Type.Class == stun.ClassErrorResponse {
		var code stun.ErrorCodeAttribute
		if err = code.GetFrom(res); err == nil {
			if code.Code == stun.CodeStaleNonce {
				c.setNonceFromMsg(res)

				return false, errTryAgain
			}

			// A well-formed non-438 error response is a permanent refresh
			// rejection: surface it as a typed value.
			return false, &stun.TurnError{
				StunMessageType: res.Type,
				ErrorCodeAttr:   code,
			}
		}

		return false, fmt.Errorf("%s", res.Type)
	}

	// Getting lifetime from response
	var updatedLifetime proto.Lifetime
	if err := updatedLifetime.GetFrom(res); err != nil {
		return false, fmt.Errorf("%w: %w", errFailedToGetLifetime, err)
	}
	if updatedLifetime.Duration == 0 {
		return false, errZeroRemainingLifetime
	}

	c.setLifetime(updatedLifetime.Duration)

	return false, nil
}

func (c *UDPConn) emitRelease() error {
	msg, err := c.buildRefresh(0)
	if err != nil {
		return err
	}

	if err = c.startTransaction(msg); err != nil {
		return fmt.Errorf("%w: %w", errFailedToRefreshAllocation, err)
	}

	return nil
}

func (c *UDPConn) refreshPermissions() (sealed bool, err error) {
	addrs := c.permMap.addrs()
	if len(addrs) == 0 {
		return false, nil
	}
	return c.CreatePermissions(addrs...)
}

func (c *UDPConn) onRefreshTimers(id int) {
	switch id {
	case timerIDRefreshAlloc:
		c.refreshAllocationWithRetries()
	case timerIDRefreshPerms:
		c.refreshPermissionsWithRetries()
	}
}

func (c *UDPConn) refreshAllocationWithRetries() {
	lifetime := c.lifetime()
	if lifetime == 0 {
		c.startClose(fmt.Errorf("%w: %w", ErrAllocationRefreshFailed, errZeroRemainingLifetime))

		return
	}

	var err error
	// Limit the max retries on errTryAgain to 3
	// when stale nonce returns, sencond retry should succeed
	for range maxRetryAttempts {
		var sealed bool
		sealed, err = c.refreshAllocation(lifetime)
		if sealed {
			return
		}
		if !errors.Is(err, errTryAgain) {
			break
		}
	}
	if err != nil {
		// The periodic schedule at lifetime/2 offers no effective retry
		// before server expiry: a standing failure is permanent. This worker
		// seals directly but never joins itself; caller Close remains the join.
		c.startClose(fmt.Errorf("%w: %w", ErrAllocationRefreshFailed, err))
	}
}

func (c *UDPConn) refreshPermissionsWithRetries() {
	var err error
	for range maxRetryAttempts {
		var sealed bool
		sealed, err = c.refreshPermissions()
		if sealed {
			return
		}
		if !errors.Is(err, errTryAgain) {
			break
		}
	}
	if err != nil {
		// Permission failure terminalizes prepared bindings without sealing the
		// Allocation; there is no upward lifecycle callback or fallback emitter.
		c.failPreparedBindings(err)
	}
}

func (c *UDPConn) nonce() stun.Nonce {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	return c._nonce
}

func (c *UDPConn) setNonce(nonce stun.Nonce) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c._nonce = nonce
}

func (c *UDPConn) lifetime() time.Duration {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	return c._lifetime
}

func (c *UDPConn) setLifetime(lifetime time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c._lifetime = lifetime
}
