package owner_test

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/owner"
)

func TestOwnerGetRejectsBlankOrNil(t *testing.T) {
	restoreExtractor(t)
	for _, c := range []any{nil, "", " ", "\t\n"} {
		owner.SetExtractor(staticExtractor(c))
		got, ok := owner.Get(context.Background())
		if ok || got != nil {
			t.Fatalf("owner.Get with extractor returning (%#v, true) = (%#v, %v); want (nil, false)", c, got, ok)
		}
	}
}
