// Package clientdeadline credits a file whose only deadline is WithDeadline.
package clientdeadline

import (
	"context"
	"net/http"
	"time"
)

func fetch(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithDeadline(ctx, time.Now().Add(time.Second))
}

func neighbor(url string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
