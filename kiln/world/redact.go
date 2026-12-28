package world

import "github.com/DonaldMurillo/gofastr/internal/dsnredact"

// RedactedSecret is the placeholder used for masked credentials in World output.
const RedactedSecret = "[redacted]"

// Redacted returns a shallow copy of w with credentials masked.
func Redacted(w *World) *World {
	if w == nil {
		return nil
	}
	out := *w
	if out.App.Auth.JWTSecret != "" {
		out.App.Auth.JWTSecret = RedactedSecret
	}
	if out.App.Admin.SeedPassword != "" {
		out.App.Admin.SeedPassword = RedactedSecret
	}
	if dsnredact.HasSecret(out.App.DBURL) {
		out.App.DBURL = RedactedSecret
	}
	return &out
}
