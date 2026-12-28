package appgen

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"strings"
	"testing"
)

// A spec whose fields collide through an operator suffix (`status` and
// `status_ne`) used to pass the duplicate-flag check — which never
// looked at -ne — and panic inside flag.FlagSet when the generated CLI
// ran. The check now derives the flag set from the same operator table
// the emitter uses, so the spec is refused at generate time naming both
// fields.
func TestRenderCLI_SuffixFieldFlagCollision(t *testing.T) {
	t.Parallel()
	decls := []framework.EntityDeclaration{{
		Name:  "invoices",
		Table: "invoices",
		Fields: []framework.FieldDeclaration{
			{Name: "status", Type: "string"},
			{Name: "status_ne", Type: "string"},
		},
	}}
	_, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
	if err == nil {
		t.Fatal("expected suffix-collision error for status/status_ne, got nil")
	}
	assertContains(t, err.Error(), "status", "status_ne", "--status-ne")
}

// declTypeForType names the declaration spelling of every schema field
// type the generator accepts.
var declTypeForType = map[schema.FieldType]string{
	schema.String:    "string",
	schema.Text:      "text",
	schema.Int:       "int",
	schema.Float:     "float",
	schema.Decimal:   "decimal",
	schema.Bool:      "bool",
	schema.Enum:      "enum",
	schema.UUID:      "uuid",
	schema.Timestamp: "timestamp",
	schema.Date:      "date",
	schema.JSON:      "json",
	schema.Relation:  "relation",
}

// The list verb's filter table offers `<field>-<op>` exactly when the
// filter predicate accepts the operator on that column type — one
// matrix over every field type × every suffix, both directions: a flag
// the server answers 400 must not ship, and one it accepts must not be
// hidden (the old hardcoded Comparable/Likeable lists did both).
func checkFilterOpMatrix(t *testing.T, tpe schema.FieldType, declType, table string) {
	t.Helper()
	for _, s := range filter.FilterSuffixes {
		if s.Op == filter.OpIn {
			continue
		}
		flagRow := `{flag: "f-` + strings.TrimPrefix(s.Suffix, "_") + `", param: "f` + s.Suffix + `"`
		if has := strings.Contains(table, flagRow); has != filter.OpSuitsType(s.Op, tpe) {
			t.Errorf("type %s: row %q present=%v, want %v", declType, flagRow, has, !has)
		}
	}
}

func TestRenderCLI_FilterFlagsMatchOpMatrix(t *testing.T) {
	for tpe, declType := range declTypeForType {
		decls := []framework.EntityDeclaration{{
			Name: "things", Table: "things",
			Fields: []framework.FieldDeclaration{{Name: "f", Type: declType}},
		}}
		spec, err := buildCLISpec(decls, CliOptions{OutDir: "cli", Binary: "myapp", verbs: "list"}, "example.com/app/entities/client")
		if err != nil {
			t.Fatalf("type %s: buildCLISpec: %v", declType, err)
		}
		var sb strings.Builder
		renderCLIListTables(&sb, spec.Entities[0])
		checkFilterOpMatrix(t, tpe, declType, sb.String())
	}
}

// The bare filter flag used to say "comma list = IN" and send
// ?status=a,b, which the server reads as equality with the literal
// "a,b". A list now has its own -in flag bound to the _in param, and the
// bare flag is equality only.
func TestRenderCLI_InFlagBindsInParam(t *testing.T) {
	t.Parallel()
	posts := renderedCLI(t, defaultCLIOptions())["posts.gen.go"]
	if !strings.Contains(posts, `{flag: "title-in", param: "title_in"`) {
		t.Errorf("posts.go has no --title-in flag bound to title_in")
	}
	if !strings.Contains(posts, `{flag: "title", param: "title", help: "filter: title equals"}`) {
		t.Errorf("the bare --title flag is not equality only")
	}
	assertNotContains(t, posts, "= IN")
}
