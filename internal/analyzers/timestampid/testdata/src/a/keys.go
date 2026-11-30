package a

import (
	"fmt"
	"time"
)

// A map key named like a credential is not a struct field.
func indexByTime(m map[string]string, sessionID string) {
	_ = map[string]string{sessionID: fmt.Sprintf("%d", time.Now().Unix())}
}
