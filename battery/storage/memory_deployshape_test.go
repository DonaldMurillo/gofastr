package storage

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryStorageDeployShape(t *testing.T) {
	c := NewMemoryStorage()
	deploytest.Run(t, c, deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Refuse},
		[]string{deploytest.Refuse, deploytest.Refuse},
	))
}
