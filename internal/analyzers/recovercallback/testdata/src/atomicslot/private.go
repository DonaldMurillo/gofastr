package atomicslot

import (
	"sync/atomic"
	"time"
)

var private atomic.Pointer[func()]

// Keep is exported but no Set/On/Register/With/Use/Add API.
func Keep(callback func()) { private.Store(&callback) }

func RunPrivate(ticker *time.Ticker) {
	for range ticker.C {
		if callback := private.Load(); callback != nil {
			(*callback)()
		}
	}
}
