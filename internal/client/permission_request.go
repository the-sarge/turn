// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"github.com/pion/stun/v3"
)

var errPermissionRequestSize = errors.New("turn: permission request exceeds datagram size limit")

// Reserve the header (20), three text attribute headers (12), MESSAGE-INTEGRITY
// (24) and FINGERPRINT (8). Use the same nonce for sizing and serialization.
func (c *UDPConn) permissionRoom(nonce stun.Nonce) int {
	padded := func(b []byte) int { return (len(b) + 3) &^ 3 }
	return c.permissionRequestLimit - 1 - 64 - padded(c.username) - padded(c.realm) - padded(nonce)
}

func peerAttributeSize(ip netip.Addr) int {
	return 8 + ip.BitLen()/8 // TLV header, family/port and address
}

// Retry authority comes only from the current authenticated response.
// A socket failure can wrap a previous permission attempt's error.
type permissionOutcome uint8

const (
	permissionFinal permissionOutcome = iota
	permissionSealed
	permissionChallenged
)

// CreatePermissions submits one authenticated request.
func (c *UDPConn) CreatePermissions(addrs ...netip.AddrPort) (permissionOutcome, error) {
	return c.sendPermissions(c.nonce(), addrs)
}

func (c *UDPConn) sendPermissions(nonce stun.Nonce, addrs []netip.AddrPort) (permissionOutcome, error) {
	if c.isClosed() {
		return permissionSealed, c.closedErr()
	}
	room := c.permissionRoom(nonce)
	for _, addr := range addrs {
		room -= peerAttributeSize(addr.Addr())
		if room < 0 {
			return permissionFinal, errPermissionRequestSize
		}
	}
	setters := []stun.Setter{
		stun.TransactionID,
		stun.NewType(stun.MethodCreatePermission, stun.ClassRequest),
	}

	for _, addr := range addrs {
		setters = append(setters, peerAddress(addr))
	}

	setters = append(setters,
		c.username,
		c.realm,
		nonce,
		c.integrity,
		stun.Fingerprint)

	msg, err := stun.Build(setters...)
	if err != nil {
		return permissionFinal, err
	}

	if len(msg.Raw) >= c.permissionRequestLimit || int(binary.BigEndian.Uint16(msg.Raw[2:4])) != len(msg.Raw)-20 {
		return permissionFinal, errPermissionRequestSize
	}
	res, sealed, err := c.performTransaction(msg)
	if sealed {
		return permissionSealed, err
	}
	if err != nil {
		return permissionFinal, err
	}

	if res.Type.Class == stun.ClassErrorResponse {
		var code stun.ErrorCodeAttribute
		if err = code.GetFrom(res); err == nil {
			if code.Code == stun.CodeStaleNonce {
				c.setNonceFromMsg(res)

				return permissionChallenged, errTryAgain
			}

			turnError := &stun.TurnError{
				StunMessageType: res.Type,
				ErrorCodeAttr:   code,
			}

			return permissionFinal, turnError
		}

		return permissionFinal, fmt.Errorf("%s: %w", res.Type, err)
	}

	return permissionFinal, nil
}
