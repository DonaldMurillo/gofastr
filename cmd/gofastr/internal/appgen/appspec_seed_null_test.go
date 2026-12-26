package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

// A null in a seed row stores nothing. Written as text it is a value the
// column refuses, and the app never starts.
func TestSeedNullStaysNullForEveryType(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"string", "text", "int", "float", "decimal", "bool", "enum", "uuid", "timestamp", "date", "json", "image", "file", "relation"} {
		bp := seedBp(
			[]framework.FieldDeclaration{{Name: "blank", Type: typ, Values: []string{"a"}, To: "posts"}},
			appspec.AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"blank": nil}}},
		)
		if stubs := RenderAppSpecStubs(bp); !strings.Contains(stubs, `{"blank": nil},`) {
			t.Errorf("a null on a %s column is seeded as %s", typ, stubs[strings.Index(stubs, `{"blank"`):])
		}
	}
}
