package search_test

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/framework"
)

// TestSearchBatteryInterface verifies that NewBattery returns a value that
// satisfies framework.Battery.
func TestSearchBatteryInterface(t *testing.T) {
	b := search.NewBattery(search.NewMemory())

	var _ framework.Battery = b

	if b.Name() != "search" {
		t.Errorf("Name() = %q, want 'search'", b.Name())
	}
}

type closingBackend struct {
	search.Backend
	closed *int
}

func (c closingBackend) Close() error { *c.closed++; return errors.New("flush failed") }

func TestSearchBatteryStopClosesOnlyAClosableBackend(t *testing.T) {
	ctx, mem, closed := t.Context(), search.NewMemory(), 0
	b := search.NewBattery(closingBackend{mem, &closed})
	if b.Backend() != search.Backend(closingBackend{mem, &closed}) || b.Init(nil) != nil || b.OnStart(ctx) != nil || closed != 0 {
		t.Fatal("battery does not hand back its backend or start without closing it")
	}
	if err := b.OnStop(ctx); err == nil || err.Error() != "flush failed" || closed != 1 {
		t.Fatalf("OnStop = %v after %d closes, want the backend's Close error once", err, closed)
	}
	if err := search.NewBattery(struct{ search.Backend }{mem}).OnStop(ctx); err != nil {
		t.Fatalf("stopping a backend with no Close = %v", err)
	}
}
