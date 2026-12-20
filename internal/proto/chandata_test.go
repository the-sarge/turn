// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package proto

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelData_Encode(t *testing.T) {
	chanData := &ChannelData{
		Data:   []byte{1, 2, 3, 4},
		Number: MinChannelNumber + 1,
	}
	chanData.Encode()
	b := &ChannelData{}
	b.Raw = append(b.Raw, chanData.Raw...)
	require.NoError(t, b.Decode())
	assert.True(t, b.Equal(chanData))
	assert.True(t, IsChannelData(b.Raw) && IsChannelData(chanData.Raw))
}

func TestChannelData_Equal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		a, b  *ChannelData
		value bool
	}{
		{
			//nolint:goconst // Subtest label; a constant would break the table's literal names.
			name:  "nil",
			value: true,
		},
		{
			name: "nil to non-nil",
			b:    &ChannelData{},
		},
		{
			name: "equal",
			b: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3},
			},
			a: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3},
			},
			value: true,
		},
		{
			name: "number",
			b: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3},
			},
			a: &ChannelData{
				Number: MinChannelNumber + 1,
				Data:   []byte{1, 2, 3},
			},
		},
		{
			name: "length",
			b: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3},
			},
			a: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3, 4},
			},
		},
		{
			name: "data",
			b: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 3},
			},
			a: &ChannelData{
				Number: MinChannelNumber,
				Data:   []byte{1, 2, 2},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.value, tc.a.Equal(tc.b))
		})
	}
}

func TestChannelData_Decode(t *testing.T) {
	for _, tc := range []struct {
		name string
		buf  []byte
		err  error
	}{
		{
			name: "nil",
			err:  io.ErrUnexpectedEOF,
		},
		{
			name: "small",
			buf:  []byte{1, 2, 3},
			err:  io.ErrUnexpectedEOF,
		},
		{
			name: "zeroes",
			buf:  []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			err:  ErrInvalidChannelNumber,
		},
		{
			name: "bad chan number",
			buf:  []byte{63, 255, 0, 0, 0, 4, 0, 0, 1, 2, 3, 4},
			err:  ErrInvalidChannelNumber,
		},
		{
			name: "bad length",
			buf:  []byte{0x40, 0x40, 0x02, 0x23, 0x16, 0, 0, 0, 0, 0, 0, 0},
			err:  ErrBadChannelDataLength,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &ChannelData{
				Raw: tc.buf,
			}
			assert.ErrorIs(t, m.Decode(), tc.err)
		})
	}
}

func TestChannelData_Reset(t *testing.T) {
	d := ChannelData{Raw: []byte{0x40, 1, 0, 4, 1, 2, 3, 4}}
	require.NoError(t, d.Decode())
	require.Equal(t, 4, d.Length)
	require.NotEmpty(t, d.Data)
	require.NotEmpty(t, d.Raw)

	d.Reset()
	assert.Zero(t, d.Length)
	assert.Empty(t, d.Data)
	assert.Empty(t, d.Raw)

	d.Raw = []byte{0x40, 2, 0, 2, 5, 6}
	require.NoError(t, d.Decode())
	assert.Equal(t, ChannelNumber(0x4002), d.Number)
	assert.Equal(t, 2, d.Length)
	assert.Equal(t, []byte{5, 6}, d.Data)
}

func TestIsChannelData(t *testing.T) {
	for _, tc := range []struct {
		name  string
		buf   []byte
		value bool
	}{
		{"nil", nil, false},
		{"small", []byte{1, 2, 3, 4}, false},
		{"zeroes", make([]byte, 12), false},
		{"short header", []byte{0x40, 0, 0}, false},
		{"below minimum", []byte{0x3f, 0xff, 0, 0}, false},
		{"minimum", []byte{0x40, 0, 0, 0}, true},
		{"maximum", []byte{0x7f, 0xff, 0, 0}, true},
		{"above maximum", []byte{0x80, 0, 0, 0}, false},
		{"unpadded", []byte{0x40, 1, 0, 1, 0xaa}, true},
		{"padded", []byte{0x40, 1, 0, 1, 0xaa, 0, 0, 0}, true},
		{"truncated", []byte{0x40, 1, 0, 2, 0xaa}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.value, IsChannelData(tc.buf))
		})
	}
}

func BenchmarkIsChannelData(b *testing.B) {
	buf := []byte{64, 0, 0, 0, 0, 4, 0, 0, 1, 2, 3}
	b.ReportAllocs()
	b.SetBytes(int64(len(buf)))
	for range b.N {
		IsChannelData(buf)
	}
}

func BenchmarkChannelData_Encode(b *testing.B) {
	d := &ChannelData{
		Data:   []byte{1, 2, 3, 4},
		Number: MinChannelNumber + 1,
	}
	b.ReportAllocs()
	b.SetBytes(4 + channelDataHeaderSize)
	for range b.N {
		d.Encode()
	}
}

func BenchmarkChannelData_Decode(b *testing.B) {
	d := &ChannelData{
		Data:   []byte{1, 2, 3, 4},
		Number: MinChannelNumber + 1,
	}
	d.Encode()
	buf := make([]byte, len(d.Raw))
	copy(buf, d.Raw)
	b.ReportAllocs()
	b.SetBytes(4 + channelDataHeaderSize)
	for range b.N {
		d.Reset()
		d.Raw = buf
		assert.NoError(b, d.Decode())
	}
}

func TestChromeChannelData(t *testing.T) {
	var (
		r = bytes.NewReader(loadData(t, "02_chandata.hex"))
		s = bufio.NewScanner(r)

		data     [][]byte
		messages []*ChannelData
	)
	// Decoding hex data into binary.
	for s.Scan() {
		b, err := hex.DecodeString(s.Text())
		require.NoError(t, err)
		data = append(data, b)
	}
	// All hex streams decoded to raw binary format and stored in data slice.
	// Decoding packets to messages.
	for i, packet := range data {
		chanData := new(ChannelData)
		chanData.Raw = packet
		require.NoError(t, chanData.Decode(), "Packet %d errored", i)

		encoded := &ChannelData{
			Data:   chanData.Data,
			Number: chanData.Number,
		}
		encoded.Encode()
		decoded := new(ChannelData)
		decoded.Raw = encoded.Raw
		require.NoError(t, decoded.Decode())
		assert.True(t, decoded.Equal(chanData))

		messages = append(messages, chanData)
	}
	assert.Len(t, messages, 2, "unexpected number of messages")
}
