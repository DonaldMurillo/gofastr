package a

import (
	"fmt"
	"time"
)

// A test mints a predictable id on purpose.
func fixtureToken() string {
	token := fmt.Sprintf("t-%d", time.Now().UnixNano())
	return token
}
