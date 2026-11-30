package a

import (
	"crypto/rsa"
	"math/big"
)

// A test builds a key from a fixed test vector.
func keyFromVector(raw []byte) *rsa.PublicKey {
	return &rsa.PublicKey{N: new(big.Int).SetBytes(raw), E: 65537}
}
