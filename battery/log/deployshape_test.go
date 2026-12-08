package log

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestDefaultFileSinkDeployShape(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ephemeral := deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}

	_, fileOnly := newConsoleApp(t, Config{Console: ConsoleOff})
	if got := fileOnly.CheckDeployShape(ephemeral); len(got) != 1 || got[0].Refuse {
		t.Fatalf("file sink only, ephemeral disk: %+v", got)
	}
	if got := fileOnly.CheckDeployShape(deploy.Shape{Replicas: 1, Disk: deploy.Persistent}); len(got) != 0 {
		t.Fatalf("file sink only, persistent disk: %+v", got)
	}

	_, withConsole := newConsoleApp(t, Config{Console: ConsoleOn})
	if got := withConsole.CheckDeployShape(ephemeral); len(got) != 0 {
		t.Fatalf("console on: %+v", got)
	}
	sharedDisk := deploy.Shape{Replicas: 2, Disk: deploy.Shared}
	if got := withConsole.CheckDeployShape(sharedDisk); len(got) != 1 || got[0].Refuse {
		t.Fatalf("default file sink, replicas on a shared disk: %+v", got)
	}
	if got := withConsole.CheckDeployShape(deploy.Shape{Replicas: 2, Disk: deploy.Persistent}); len(got) != 0 {
		t.Fatalf("default file sink, replicas on their own disks: %+v", got)
	}

	_, ownSink := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff})
	for _, shape := range []deploy.Shape{ephemeral, sharedDisk} {
		if got := ownSink.CheckDeployShape(shape); len(got) != 0 {
			t.Fatalf("own sink on %v: %+v", shape, got)
		}
	}
}
