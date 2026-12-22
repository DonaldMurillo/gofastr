package telemetry

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

// The number is telemetry.md's, written out.
func TestAlertsAreCheckedEvery15Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, err := itel.NewWriter(itel.Config{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		var rounds atomic.Int32
		p := New(Config{})
		p.readHost = func(time.Time) itel.HostReading {
			rounds.Add(1)
			p.hostMinute = 0 // read again on the next round
			return itel.HostReading{}
		}
		stop, done := make(chan struct{}), make(chan struct{})
		go p.watch(nil, w, itel.NewRollup(), nil, stop, done)
		for n := range int32(3) {
			time.Sleep(15*time.Second - time.Nanosecond)
			synctest.Wait()
			if got := rounds.Load(); got != n {
				t.Errorf("%d rounds just before %ds, want %d", got, 15*(n+1), n)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if got := rounds.Load(); got != n+1 {
				t.Errorf("%d rounds at %ds, want %d", got, 15*(n+1), n+1)
			}
		}
		close(stop)
		<-done
	})
}
