package a

import (
	"crypto/rand"
	"fmt"
	"time"
)

// Eight random bytes beside the clock do not make a credential.
func shortRandomToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	token := fmt.Sprintf("%d-%x", time.Now().UnixNano(), b) // want `token minted from wall-clock time is enumerable`
	return token
}
