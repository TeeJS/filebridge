package quickxor

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"math/big"
	"testing"
)

// reference follows Microsoft's description word for word, one byte at a time: turn a
// 160-bit register by 11 bits for each byte, then add the length to its end.
func reference(data []byte) string {
	register := new(big.Int)
	full := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), bits), big.NewInt(1))
	for i, b := range data {
		at := uint(i * shift % bits)
		value := new(big.Int).Lsh(big.NewInt(int64(b)), at)
		register.Xor(register, new(big.Int).And(value, full))
		register.Xor(register, new(big.Int).Rsh(value, bits))
	}
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(data)))
	register.Xor(register, new(big.Int).Lsh(new(big.Int).SetBytes(length[:]), bits-64))
	big := register.FillBytes(make([]byte, Size))
	little := make([]byte, Size)
	for i, b := range big {
		little[Size-1-i] = b
	}
	return base64.StdEncoding.EncodeToString(little)
}

func TestQuickXor(t *testing.T) {
	for input, want := range map[string]string{
		"":  "AAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"J": "SgAAAAAAAAAAAAAAAQAAAAAAAAA=",
	} {
		h := New()
		h.Write([]byte(input))
		if got := Text(h); got != want {
			t.Errorf("%q: %s, want %s", input, got, want)
		}
	}
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i*7 + i/13)
	}
	for _, size := range []int{1, 14, 15, 19, 20, 159, 160, 161, 320, 777, 1000} {
		want := reference(data[:size])
		whole := New()
		whole.Write(data[:size])
		if got := Text(whole); got != want {
			t.Errorf("%d bytes: %s, want %s", size, got, want)
		}
		pieces := New()
		for part := range bytes.SplitSeq(data[:size], []byte{data[3]}) {
			pieces.Write(part)
			if int(pieces.(*digest).length) < size {
				pieces.Write([]byte{data[3]})
			}
		}
		if got := Text(pieces); got != want {
			t.Errorf("%d bytes in pieces: %s, want %s", size, got, want)
		}
	}
}
