package livehub

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// A content tag is the first 8 bytes of the HTML's SHA-256 at any
// length, and computing it does not copy the HTML: the allocations stay
// the same for a 64 KiB region as for a short one.
func TestContentTagHashesWithoutCopying(t *testing.T) {
	for _, n := range []int{0, 1, 511, 512, 513, 64 << 10} {
		html := strings.Repeat("x", n)
		sum := sha256.Sum256([]byte(html))
		if got, want := contentTag(render.HTML(html)), hex.EncodeToString(sum[:8]); got != want {
			t.Fatalf("len %d: tag %s, want %s", n, got, want)
		}
	}
	short, long := render.HTML("<li>a</li>"), render.HTML(strings.Repeat("<li>row</li>", 6000))
	a := testing.AllocsPerRun(50, func() { contentTag(short) })
	b := testing.AllocsPerRun(50, func() { contentTag(long) })
	if b > a {
		t.Fatalf("a 72 KB region allocates %v times, a short one %v: the hash copies the HTML", b, a)
	}
}
