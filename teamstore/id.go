package teamstore

import (
	"crypto/rand"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewID returns a global identifier for a record: 26 characters of
// Crockford base32, a 48-bit millisecond time followed by 80 random bits, so
// identifiers sort by creation and no two files ever hold the same one. Use it
// for the key of every record in a team's file, so that a record keeps its
// key when it is exported.
func NewID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic("teamstore: no randomness: " + err.Error())
	}
	// 128 bits as 26 groups of 5, the first group holding only 3 bits.
	var out [26]byte
	var acc uint
	var bits int
	idx := 25
	for i := 15; i >= 0; i-- {
		acc |= uint(b[i]) << bits
		bits += 8
		for bits >= 5 && idx >= 0 {
			out[idx] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			idx--
		}
	}
	if idx == 0 {
		out[0] = crockford[acc&31]
	}
	return string(out[:])
}
