package upload

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestLocalStorageDeployShape(t *testing.T) {
	c := NewLocalStorage(t.TempDir())
	deploytest.Run(t, c, []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Shared}, Want: nil},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Persistent}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 3}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 3, Disk: deploy.Ephemeral}, Want: []string{deploytest.Refuse, deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: nil},
	})
}
