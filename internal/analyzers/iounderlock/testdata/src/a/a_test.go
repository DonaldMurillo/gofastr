package a

import (
	"context"
	"net/http"
	"sync"
)

var testMu sync.Mutex

func fetchInTest(ctx context.Context, c *http.Client, u string) { // want fetchInTest:`doesIO\(\(\*http\.Client\)\.Get, net=true\)`
	testMu.Lock()
	defer testMu.Unlock()
	_, _ = c.Get(u)
}
