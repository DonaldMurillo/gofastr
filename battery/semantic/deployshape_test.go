package semantic

import (
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestIndexDeployShapeWarnings(t *testing.T) {
	inMemory, err := Open(Options{Embedder: NewStubEmbedder(16)})
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := Open(Options{Embedder: NewStubEmbedder(16), Path: filepath.Join(t.TempDir(), "idx")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = onDisk.Close() })
	shared, err := Open(Options{Embedder: NewStubEmbedder(16), Store: sharedFlat{NewFlatStore(16, "stub")}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		ix    Index
		shape deploy.Shape
		want  int
	}{
		{"memory, one persistent replica", inMemory, deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, 0},
		{"memory, replicas", inMemory, deploy.Shape{Replicas: 2}, 1},
		{"memory, scale to zero", inMemory, deploy.Shape{ScaleToZero: true}, 1},
		{"path, ephemeral", onDisk, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 1},
		{"path, scale to zero on a persistent disk", onDisk, deploy.Shape{ScaleToZero: true, Disk: deploy.Persistent}, 0},
		{"memory, replicas scaled to zero", inMemory, deploy.Shape{Replicas: 2, ScaleToZero: true}, 2},
		{"memory, ephemeral", inMemory, deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 0},
		{"path, replicas on a shared disk", onDisk, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 2},
		{"memory, replicas on a shared disk", inMemory, deploy.Shape{Replicas: 2, Disk: deploy.Shared}, 1},
		{"path, replicas on a persistent disk", onDisk, deploy.Shape{Replicas: 2, Disk: deploy.Persistent}, 1},
		{"shared store", shared, deploy.Shape{Replicas: 2, ScaleToZero: true, Disk: deploy.Ephemeral}, 0},
	}
	for _, tc := range cases {
		got := NewPlugin(tc.ix).CheckDeployShape(tc.shape)
		if len(got) != tc.want {
			t.Errorf("%s: %+v, want %d warnings", tc.name, got, tc.want)
		}
		for _, f := range got {
			if f.Refuse {
				t.Errorf("%s: semantic findings only warn: %+v", tc.name, f)
			}
		}
	}
}
