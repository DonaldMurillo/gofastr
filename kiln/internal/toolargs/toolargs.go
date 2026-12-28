// Package toolargs decodes and dispatches Kiln tool calls across all transports.
package toolargs

import (
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Decode unmarshals body into dst strictly while preserving big integers.
func Decode(body []byte, dst any) error {
	if err := handler.UnmarshalStrict(body, dst, handler.UseNumber()); err != nil {
		return err
	}
	return jsonexact.Settle(dst)
}
