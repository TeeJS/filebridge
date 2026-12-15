// Package quickxor is Microsoft's QuickXorHash, the only checksum OneDrive gives for
// every file. It finds damaged downloads; it is not a security hash.
package quickxor

import (
	"encoding/base64"
	"encoding/binary"
	"hash"
)

const (
	Size  = 20
	bits  = 8 * Size
	shift = 11
)

type digest struct {
	// Bytes that are 160 apart land on the same place in the result, so one round of
	// 160 is all that has to be kept.
	round  [bits]byte
	length uint64
}

func New() hash.Hash { return &digest{} }

func (d *digest) Write(data []byte) (int, error) {
	at := int(d.length % bits)
	for _, b := range data {
		d.round[at] ^= b
		if at++; at == bits {
			at = 0
		}
	}
	d.length += uint64(len(data))
	return len(data), nil
}

func (d *digest) Sum(prefix []byte) []byte {
	var out [Size]byte
	for i, b := range d.round {
		at := i * shift % bits
		moved := uint16(b) << (at % 8)
		out[at/8] ^= byte(moved)
		out[(at/8+1)%Size] ^= byte(moved >> 8)
	}
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], d.length)
	for i, b := range length {
		out[Size-8+i] ^= b
	}
	return append(prefix, out[:]...)
}

func (d *digest) Reset()         { *d = digest{} }
func (d *digest) Size() int      { return Size }
func (d *digest) BlockSize() int { return 64 }

// Text is the form Microsoft reports a hash in.
func Text(h hash.Hash) string { return base64.StdEncoding.EncodeToString(h.Sum(nil)) }
