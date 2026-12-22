package fanout

import (
	"testing"

	"github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

// The listener opens dsn itself and logs why it cannot connect.
func TestListenerLogHidesAnUnreadableAddress(t *testing.T) {
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	for _, dsn := range pgtest.UnreadableDSNs {
		_, err := pq.NewConfig(dsn)
		if err == nil {
			t.Fatalf("%s: lib/pq reads it", dsn)
		}
		for _, event := range []pq.ListenerEventType{pq.ListenerEventConnectionAttemptFailed, pq.ListenerEventDisconnected} {
			sink.Reset()
			(&PostgresFanout{table: "t"}).onListenerEvent(event, err)
			pgtest.HidesUnreadableDSN(t, dsn, sink.Get("err"))
		}
	}
}
