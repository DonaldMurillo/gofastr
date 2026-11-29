package telemetry_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/importcheck"
)

func TestStoreDoesNotLinkTheOTelSDK(t *testing.T) {
	importcheck.Run(t, importcheck.Ban{
		Deny:      "go.opentelemetry.io/otel/sdk/trace",
		Primitive: "telemetry.collector",
		Why:       "An app that sends its spans elsewhere links the file store without the OpenTelemetry SDK.",
		Instead:   "Read the SDK's spans in internal/telemetry/otelspan.",
	})
}
