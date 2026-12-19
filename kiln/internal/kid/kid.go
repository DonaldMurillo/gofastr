// Package kid mints unpredictable hex identifiers for Kiln.
package kid

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// Hex returns n crypto/rand bytes as a 2n-character lowercase hex string.
func Hex(n int) string {
	if n <= 0 {
		panic(fmt.Sprintf("kid: Hex(%d): want a positive byte count", n))
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("kid: crypto/rand unavailable: %v", err))
	}
	return hex.EncodeToString(b)
}
