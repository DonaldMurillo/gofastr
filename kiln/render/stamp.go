package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// WorldStamp returns a short SHA-256 hex digest of w's JSON form, or "" on marshal error.
func WorldStamp(w *world.World) string {
	b, err := json.Marshal(w)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
