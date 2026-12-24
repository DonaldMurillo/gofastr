package needs

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/db"
)

// A write that recorded its failure after its call could end is a data race
// here, so -race fails this test. The gap is too short for a plain run to see.
func TestAFailedWriteIsKnownWhenItsCallEnds(t *testing.T) {
	ctx, refused := db.WithTx(context.Background(), new(sql.Tx)), errors.New("refused")
	for range 100 {
		s := &scope{ctx: ctx, app: &App{}, site: &site{}}
		started, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			_ = lent{s: s}.write(ctx, func(context.Context, *sql.Tx) error {
				close(started)
				return refused
			})
		}()
		<-started
		if err := s.end(); err != refused {
			t.Fatalf("the call ends with %v, want the failure of the write it waited for", err)
		}
		<-done
	}
}
