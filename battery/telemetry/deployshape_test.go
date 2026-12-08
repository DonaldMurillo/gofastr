package telemetry_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestTelemetryDeployShapeWarnings(t *testing.T) {
	cases := []struct {
		name  string
		cfg   telemetry.Config
		shape deploy.Shape
		says  []string
	}{
		{name: "one persistent replica", cfg: telemetry.Config{Heartbeat: "https://hc.example.com/ping"}, shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}},
		{name: "ephemeral disk", shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, says: []string{"ephemeral disk loses"}},
		{name: "replicas with alerts", shape: deploy.Shape{Replicas: 3}, says: []string{"Each of the 3 replicas checks telemetry alerts"}},
		{name: "replicas without alerts", cfg: telemetry.Config{NoAlerts: true}, shape: deploy.Shape{Replicas: 3}},
		{name: "scaled to zero without a heartbeat", shape: deploy.Shape{Replicas: 1, ScaleToZero: true}},
		{name: "replicas on a shared disk", cfg: telemetry.Config{NoAlerts: true}, shape: deploy.Shape{Replicas: 2, Disk: deploy.Shared}, says: []string{"is on the shared disk"}},
		{name: "heartbeat scaled to zero", cfg: telemetry.Config{Heartbeat: "https://hc.example.com/ping"}, shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, says: []string{"heartbeat stops"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := start(t, tc.cfg)
			got := app.tel.CheckDeployShape(tc.shape)
			if len(got) != len(tc.says) {
				t.Fatalf("%+v, want %d findings", got, len(tc.says))
			}
			for i, f := range got {
				if f.Refuse || !strings.Contains(f.Problem, tc.says[i]) {
					t.Fatalf("finding %d: %+v, want a warning saying %q", i, f, tc.says[i])
				}
			}
		})
	}
}
