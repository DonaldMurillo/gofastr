package search

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryDeployShape(t *testing.T) {
	m := NewMemory()
	t.Cleanup(func() { _ = m.Close() })
	deploytest.Run(t, NewBattery(m), deploytest.Grid(
		[]string{deploytest.Warn},
		[]string{deploytest.Warn},
		[]string{deploytest.Warn, deploytest.Warn},
	))
}
