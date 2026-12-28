// Package ulid implements 128-bit lexicographically sortable Crockford base32 ULIDs.
package ulid

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Length is the number of characters in a ULID string.
const (
	Length            = 26
	crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

// ULID is a 128-bit identifier.
type ULID [16]byte

var decodeTable [256]byte

func init() {
	for i := range decodeTable {
		decodeTable[i] = 0xff
	}
	for i, c := range []byte(crockfordAlphabet) {
		decodeTable[c] = byte(i)
		if c >= 'A' && c <= 'Z' {
			decodeTable[c+'a'-'A'] = byte(i)
		}
	}
}

// Constructors and predicates.
func New() (ULID, error)              { return NewAt(time.Now()) }
func FromSeed(seed []byte) (u ULID)   { copy(u[:], seed); return u }
func IsValid(s string) bool           { _, err := Parse(s); return err == nil }
func MustNew() ULID                   { return must(New()) }
func MustNewPrefixed(p string) string { return must(NewPrefixed(p)) }
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func NewAt(t time.Time) (ULID, error) {
	var u ULID
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(t.UnixMilli()))
	copy(u[:6], b[2:])
	if _, err := rand.Read(u[6:]); err != nil {
		return ULID{}, fmt.Errorf("ulid: random read: %w", err)
	}
	return u, nil
}
func (u ULID) String() string {
	var out [Length]byte
	out[0] = crockfordAlphabet[u[0]>>5]
	carry, bits, idx := uint64(u[0]&0x1F), 5, 1
	for i := 1; i < 16; i++ {
		carry = (carry << 8) | uint64(u[i])
		for bits += 8; bits >= 5; idx++ {
			bits -= 5
			out[idx] = crockfordAlphabet[(carry>>bits)&0x1F]
		}
	}
	return string(out[:])
}
func Parse(s string) (ULID, error) {
	if len(s) != Length {
		return ULID{}, fmt.Errorf("ulid: invalid length %d (want %d)", len(s), Length)
	}
	v0 := decodeTable[s[0]]
	if v0 == 0xff {
		return ULID{}, errors.New("ulid: invalid character")
	}
	if v0 >= 8 {
		return ULID{}, errors.New("ulid: overflow")
	}
	var u ULID
	carry, bits, idx := uint32(v0), 3, 0
	for i := 1; i < Length; i++ {
		v := decodeTable[s[i]]
		if v == 0xff {
			return ULID{}, errors.New("ulid: invalid character")
		}
		carry = (carry << 5) | uint32(v)
		if bits += 5; bits >= 8 {
			bits -= 8
			u[idx], idx = byte(carry>>bits), idx+1
		}
	}
	return u, nil
}
func (u ULID) Time() time.Time {
	var b [8]byte
	copy(b[2:], u[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(b[:])))
}
func NewPrefixed(prefix string) (string, error) {
	u, err := New()
	if err != nil {
		return "", err
	}
	return strings.ToLower(prefix) + "_" + u.String(), nil
}
func SplitPrefixed(s string) (prefix string, u ULID, err error) {
	prefix, body, ok := strings.CutLast(s, "_")
	if !ok || prefix == "" || body == "" {
		return "", ULID{}, errors.New("ulid: missing prefix or body")
	}
	if u, err = Parse(body); err != nil {
		return "", ULID{}, err
	}
	return prefix, u, nil
}
