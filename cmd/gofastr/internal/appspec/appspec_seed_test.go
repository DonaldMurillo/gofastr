package appspec

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func seedBootSpec(entity, fields, seed string) string {
	lines := strings.Split("app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: tasks\n    crud: true\n"+entity+
		"    fields:\n      - name: title; type: string; required: true\n"+fields+
		"seed:\n  - entity: tasks\n"+seed, "\n")
	for i, line := range lines {
		if at := strings.Index(line, "- "); at >= 0 {
			lines[i] = strings.ReplaceAll(line, "; ", "\n"+strings.Repeat(" ", at+2))
		}
	}
	return strings.Join(lines, "\n")
}

func validateSeedSpec(t *testing.T, spec string) (AppSpec, error) {
	t.Helper()
	bp := mustDecode(t, spec)
	return bp, ValidateAppSpec(bp)
}

func TestSeedEmailIsCanonical(t *testing.T) {
	spec := mustDecode(t, "app:\n  admin:\n    seed_email: \" Ops@Example.com \"\n")
	if got, want := spec.App.Admin.SeedEmail, "ops@example.com"; got != want {
		t.Fatalf("SeedEmail = %q, want %q", got, want)
	}
}

func TestSeedRowsSkipServerColumnsAndMixEnums(t *testing.T) {
	decl := framework.EntityDeclaration{Name: "orders", Fields: []framework.FieldDeclaration{
		{Name: "title", Type: "string"}, {Name: "secret", Type: "string", Hidden: true},
		{Name: "total", Type: "int", ReadOnly: true}, {Name: "code", Type: "string", AutoGenerate: "uuid"},
		{Name: "created_at", Type: "timestamp"}, {Name: "tenant_id", Type: "string"},
		{Name: "status", Type: "enum", Values: []string{"open", "closed"}},
	}}
	rows := AppSpecGenerateSeedRows(decl, 6, map[string]map[string]int{"status": {"open": 1, "closed": 1}})
	for _, row := range rows {
		for _, col := range []string{"secret", "total", "code", "created_at", "tenant_id"} {
			if _, ok := row[col]; ok {
				t.Fatalf("generated row sets server column %s: %v", col, row)
			}
		}
	}
	if rows[0]["status"] == rows[1]["status"] {
		t.Fatalf("enum values not interleaved: %v then %v", rows[0]["status"], rows[1]["status"])
	}
}

func TestSeedDefaultSkewSurvivesEqualWeights(t *testing.T) {
	other := ""
	for i := 0; i < 1000 && other == ""; i++ {
		if v := fmt.Sprintf("b%d", i); appSpecSeedHash("orders|status|a")%7 == appSpecSeedHash("orders|status|"+v)%7 {
			other = v
		}
	}
	counts := map[string]int{}
	for _, v := range appSpecEnumDistribution("orders", "status", []string{"a", other}, nil, 10) {
		counts[v]++
	}
	if counts["a"] == counts[other] {
		t.Fatalf("equal default weights split 10 rows evenly: %v", counts)
	}
}

func TestSeedUUIDKeyTakesOneValuePerRow(t *testing.T) {
	decl := framework.EntityDeclaration{Name: "refs", PrimaryKey: []string{"ref"}, Fields: []framework.FieldDeclaration{{Name: "ref", Type: "uuid", Required: true}}}
	seen := map[any]bool{}
	for _, row := range AppSpecGenerateSeedRows(decl, 3, nil) {
		if seen[row["ref"]] {
			t.Fatalf("uuid key %v repeats", row["ref"])
		}
		seen[row["ref"]] = true
	}
}

func TestSeedRefusals(t *testing.T) {
	const notes = "  - name: notes\n    fields:\n      - name: title\n        type: string\n"
	for _, tc := range []struct{ name, entities, seed, want string }{
		{"a seed names its entity", notes, "  - rows:\n      - title: a\n", "entity is required"},
		{"a count is not negative", notes, "  - entity: notes\n    count: -1\n", "count must be >= 0"},
		{"a weight is not negative", notes, "  - entity: notes\n    count: 2\n    weights:\n      title:\n        a: -1\n", "must be >= 0"},
		{"a seed names a declared entity", notes, "  - entity: nope\n    rows:\n      - title: a\n", "seed targets unknown entity"},
		{"a count cannot fill a date key", "  - name: days\n    primary_key: [day]\n    fields:\n      - name: day\n        type: date\n        required: true\n", "  - entity: days\n    count: 2\n", "cannot fill the key column"},
		{"a count repeats no seeded key", "  - name: slots\n    primary_key: [n]\n    fields:\n      - name: n\n        type: int\n        required: true\n", "  - entity: slots\n    rows:\n      - n: 1001\n    count: 1\n", "already holds"},
		{"a count stays inside the key's bounds", "  - name: slots\n    primary_key: [n]\n    fields:\n      - name: n\n        type: int\n        required: true\n        max: 2\n", "  - entity: slots\n    count: 3\n", "which startup refuses"},
		{"a count does not fabricate a required relation", notes + "  - name: comments\n    fields:\n      - name: body\n        type: string\n      - name: note\n        type: relation\n        to: notes\n        required: true\n", "  - entity: comments\n    count: 2\n", "cannot fabricate the required relation"},
		{"a count fits an enum key", "  - name: levels\n    primary_key: [level]\n    fields:\n      - name: level\n        type: enum\n        values: [low, high]\n        required: true\n", "  - entity: levels\n    count: 2\n", "exceeds its key"},
		{"a reference points backwards", notes + "  - name: comments\n    fields:\n      - name: body\n        type: string\n      - name: note\n        type: relation\n        to: notes\n", "  - entity: comments\n    rows:\n      - body: hi\n        note: \"@notes.title=a\"\n  - entity: notes\n    rows:\n      - title: a\n", "is seeded later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeAndValidateYAML(t, "app:\n  name: a\n  module: example.com/a\nentities:\n"+tc.entities+"seed:\n"+tc.seed)
			assertErrContains(t, err, tc.name, tc.want)
		})
	}
}

func seedRefSpec(people, tasks, rest string) string {
	rows := func(s string) string {
		if s == "" || strings.HasPrefix(s, "count:") {
			return "    " + s + "\n"
		}
		return "    rows:\n      - " + strings.ReplaceAll(strings.ReplaceAll(s, "; ", "\n        "), " | ", "\n      - ") + "\n"
	}
	return "app:\n  name: Demo\n  module: example.com/demo\nentities:\n  - name: people\n    fields:\n      - name: email\n        type: string\n        required: true\n      - name: badge\n        type: int\n      - name: level\n        type: enum\n        values: [low, high]\n      - name: joined\n        type: date\n      - name: boss_id\n        type: relation\n        to: people\n  - name: tasks\n    fields:\n      - name: title\n        type: string\n        required: true\n      - name: person_id\n        type: relation\n        to: people\nseed:\n  - entity: people\n" + rows(people) + "  - entity: tasks\n" + rows(tasks) + rest
}

const seedRefID = "00000000-0000-4000-8000-00000000000"

func TestSeedRefusesAReferenceNoRowAnswers(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1"
	for name, tc := range map[string]struct{ people, tasks, want string }{
		"no such value":        {ada, `title: a; person_id: "@people.email=eva@example.com"`, `seed row 1 for entity "tasks" sets "person_id" to "@people.email=eva@example.com", but no row seeded before it is a people row with email "eva@example.com"`},
		"no such number":       {ada, `title: a; person_id: "@people.badge=8"`, `badge "8"`},
		"no such column":       {ada, `title: a; person_id: "@people.mail=ada@example.com"`, `a people row with mail`},
		"no such id":           {ada, "title: a; person_id: " + seedRefID + "2", `a people row with id "` + seedRefID + `2"`},
		"ids the app makes":    {"email: ada@example.com", "title: a; person_id: " + seedRefID + "1", `a people row with id`},
		"generated rows":       {"count: 3", `title: a; person_id: "@people.email=ada@example.com"`, `a people row with email "ada@example.com"`},
		"a later row":          {`email: a@example.com; boss_id: "@people.email=b@example.com" | email: b@example.com`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"the row itself":       {`email: a@example.com; boss_id: "@people.email=a@example.com"`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"an id of a later row": {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "2 | email: b@example.com; id: " + seedRefID + "2", "title: a", `seed row 1 for entity "people" sets "boss_id"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, ""))
			assertErrContains(t, err, name, tc.want)
		})
	}
}

func TestSeedAcceptsAReferenceARowMayAnswer(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1; joined: 2026-01-15"
	hook := func(entity, when string) string {
		return "hooks:\n  - id: h\n    entity: " + entity + "\n    when: " + when + "\n    handler: fillHook\n"
	}
	missing := `title: a; person_id: "@people.email=eva@example.com"`
	for name, tc := range map[string]struct{ people, tasks, rest string }{
		"a value":            {ada, `title: a; person_id: "@people.email=ada@example.com"`, ""},
		"a number":           {ada, `title: a; person_id: "@people.badge=7"`, ""},
		"an id":              {ada, "title: a; person_id: " + seedRefID + "1", ""},
		"an earlier row":     {`email: a@example.com | email: b@example.com; boss_id: "@people.email=a@example.com"`, "title: a", ""},
		"its own id":         {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "1", "title: a", ""},
		"a generated row":    {"count: 3", `title: a; person_id: "@people.level=low"`, ""},
		"a date":             {ada, `title: a; person_id: "@people.joined=2026-01-15T00:00:00Z"`, ""},
		"a hook on people":   {ada, missing, hook("people", "before_create")},
		"a hook adding rows": {ada, missing, hook("tasks", "after_create")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, tc.rest)); err != nil {
				t.Errorf("validate refused valid seed: %v", err)
			}
		})
	}
}

func TestSeedReferenceReadsTheStoredValue(t *testing.T) {
	const states = "    states:\n      field: v\n      initial: [std]\n      transitions:\n        - key: go\n          from: [std]\n          to: given\n"
	for name, tc := range map[string]struct{ entity, field string }{
		"plain":                   {"", "default: std"},
		"read-only":               {"", "default: std; read_only: true"},
		"hidden":                  {"", "default: std; hidden: true"},
		"read-only state":         {states, "default: std; read_only: true"},
		"read-only state guide":   {states + "      advisory: true\n", "default: std; read_only: true"},
		"state guide, no default": {states + "      advisory: true\n", "read_only: true"},
	} {
		for _, value := range []string{"std", "given"} {
			t.Run(name+" "+value, func(t *testing.T) {
				bp, refused := validateSeedSpec(t, seedBootSpec(tc.entity,
					"      - name: v; type: enum; values: [std, given]; "+tc.field+"\n      - name: before_id; type: relation; to: tasks\n",
					"    rows:\n      - title: One; v: given\n      - title: Two; before_id: \"@tasks.v="+value+"\"\n"))
				if found := seedReferenceFinds(t, bp, value); (refused == nil) != found {
					t.Errorf("validate says %v; app finds row: %v", refused, found)
				}
			})
		}
	}
}

func seedReferenceFinds(t *testing.T, bp AppSpec, value string) bool {
	t.Helper()
	cfg, err := bp.Entities[0].Config()
	if err != nil {
		t.Fatal(err)
	}
	db := sqltest.OpenMemory(t)
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	a.Entity("tasks", cfg)
	a.WithAuditLog(framework.AuditConfig{})
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatal(err)
	}
	ch, err := a.CrudHandler("tasks")
	if err != nil {
		t.Fatal(err)
	}
	ctx := framework.WithStateOverride(context.Background(), "seed")
	if _, err := ch.CreateOne(ctx, bp.Seed[0].Rows[0]); err != nil {
		t.Fatal(err)
	}
	rows, err := ch.ListAll(ctx, framework.ListOptions{Filters: []filter.ParsedFilter{{Field: "v", Op: filter.OpEq, Value: value}}, Limit: 1})
	return err == nil && len(rows) == 1
}

func seedTypesYAML(seedRows string) string {
	return "app:\n  name: SeedTypes\n  module: example.com/seedtypes\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n        required: true\n  - name: comments\n    fields:\n      - name: body\n        type: text\n        required: true\n      - name: post_id\n        type: relation\n        to: posts\n        required: true\n      - name: author\n        type: string\n      - name: views\n        type: int\n      - name: rating\n        type: float\n      - name: price\n        type: decimal\n      - name: published\n        type: bool\nseed:\n  - entity: posts\n    rows:\n      - title: First post\n      - title: Second post\n  - entity: comments\n    rows:\n" + seedRows
}

func TestSeedRejectsNumericRelationValue(t *testing.T) {
	wantLoadErr(t, seedTypesYAML("      - body: hi\n        post_id: 1\n"), "comments", "post_id", "1", "@posts.title=", "relation")
}

func TestSeedRejectsUnsatisfiableValueTypes(t *testing.T) {
	for _, tc := range []struct{ name, rows, want string }{
		{"int into string field", "      - body: hi\n        author: 42\n", "author"},
		{"bool into string field", "      - body: hi\n        author: true\n", "author"},
		{"string into float field", "      - body: hi\n        rating: \"4.5\"\n", "rating"},
		{"bool into float field", "      - body: hi\n        rating: true\n", "rating"},
		{"int into relation field", "      - body: hi\n        post_id: 2\n", "post_id"},
		{"bool into int field", "      - body: hi\n        views: true\n", "views"},
		{"non-numeric string into int field", "      - body: hi\n        views: many\n", "views"},
		{"fractional float into int field", "      - body: hi\n        views: 1.5\n", "views"},
		{"bool into decimal field", "      - body: hi\n        price: true\n", "price"},
		{"non-boolean string into bool field", "      - body: hi\n        published: yes\n", "published"},
	} {
		t.Run(tc.name, func(t *testing.T) { wantLoadErr(t, seedTypesYAML(tc.rows), tc.want) })
	}
}

func TestSeedAcceptsSatisfiableValueTypes(t *testing.T) {
	mustLoad(t, seedTypesYAML(`      - body: ref row
        post_id: "@posts.title=First post"
        views: 10
        rating: 4.5
        price: 19.99
        published: true
      - body: coercions row
        post_id: "@posts.title=Second post"
        author: "42"
        views: 7.0
        price: "3.50"
        published: 1
`))
}

func TestSeedErrorsReportEveryField(t *testing.T) {
	err := wantLoadErr(t, seedTypesYAML("      - body: hi\n        author: 42\n        rating: true\n      - body: also hi\n        published: maybe\n"), "author", "rating", "published")
	got := err.Error()
	if i, j := strings.Index(got, "author"), strings.Index(got, "rating"); i > j || j < 0 || i < 0 {
		t.Errorf("findings not in sorted field order:\n%s", got)
	}
}

func seedBp(fields []framework.FieldDeclaration, seeds ...AppSpecSeedEntity) AppSpec {
	return AppSpec{
		App:      AppSpecApp{Name: "SeedApp", Module: "example.com/seedapp", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: fields}},
		Seed:     seeds,
	}
}

func TestSeedRefusesDuplicateEntityBlocks(t *testing.T) {
	bp := seedBp([]framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}},
		AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"title": "first"}}},
		AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"title": "silently dropped"}}},
	)
	wantValidateErr(t, bp, "posts")
	bp.Entities = append(bp.Entities, framework.EntityDeclaration{Name: "other", Fields: []framework.FieldDeclaration{{Name: "label", Type: "string", Required: true}}})
	bp.Seed[1] = AppSpecSeedEntity{Entity: "other", Rows: []map[string]any{{"label": "x"}}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("distinct-entity seed blocks must validate: %v", err)
	}
	dir := writeSpecDir(t, map[string]string{
		"a.yml": "app:\n  name: M\n  module: example.com/m\n  db:\n    driver: sqlite\n    url: file:m.db\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n        required: true\nseed:\n  - entity: posts\n    rows:\n      - title: from file a\n",
		"b.yml": "seed:\n  - entity: posts\n    rows:\n      - title: from file b\n",
	})
	if merged, err := LoadAppSpec(dir); err == nil {
		t.Fatalf("directory merge accepted duplicate seed blocks: %+v", merged.Seed)
	}
}

func TestSeedRowUnknownColumnRefused(t *testing.T) {
	bp := seedBp([]framework.FieldDeclaration{{Name: "title", Type: "string"}}, AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"titel": "Typo"}}})
	wantValidateErr(t, bp, "titel")
	bp.Seed[0].Rows = []map[string]any{{"title": "ok"}}
	if err := ValidateAppSpec(bp); err != nil {
		t.Fatalf("declared-column row must validate: %v", err)
	}
}

func TestSeedCountFitsBoundsAndUniqueColumns(t *testing.T) {
	bp, err := validateSeedSpec(t, seedBootSpec("", `      - name: points; type: int; min: 100; max: 500
      - name: below; type: int; max: -3
      - name: rank; type: int; unique: true
      - name: slot; type: int; required: true; unique: true; min: 1; max: 60
      - name: code; type: string; required: true; unique: true; max: 3
      - name: about; type: text; min: 40
      - name: ratio; type: float; max: 1
      - name: price; type: decimal; min: 2000; max: 2000.05
      - name: sku; type: string; pattern: "^[A-Z]{3}$"
      - name: flag; type: bool; unique: true
      - name: ref; type: uuid; required: true; unique: true
`, "    count: 60\n"))
	if err != nil {
		t.Fatalf("validate refused valid seed count: %v", err)
	}
	fields, err := AppSpecEntityFields(bp.Entities[0])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]map[any]int{"rank": {}, "slot": {}, "code": {}, "ref": {}, "flag": {}}
	for i, row := range AppSpecGenerateSeedRows(bp.Entities[0], 60, nil) {
		row["price"] = AppSpecDecimalLiteral(row["price"])
		if res := schema.ValidateAll(schema.Schema{Fields: fields}, row); !res.Valid {
			t.Fatalf("row %d %v invalid: %v", i+1, row, res.Errors)
		}
		for col, rows := range seen {
			if v, ok := row[col]; ok {
				rows[v]++
			}
		}
	}
	for col, want := range map[string]int{"rank": 60, "slot": 60, "code": 60, "ref": 60, "flag": 2} {
		if len(seen[col]) != want {
			t.Errorf("unique column %s holds %d values, want %d", col, len(seen[col]), want)
		}
	}
	if seen["flag"][true] != 1 || seen["flag"][false] != 1 {
		t.Errorf("optional unique flag repeats: %v", seen["flag"])
	}
}

func TestSeedCountKeepsValuesThatFit(t *testing.T) {
	bp, err := validateSeedSpec(t, seedBootSpec("", "      - name: points; type: int; min: 0; max: 500\n      - name: price; type: decimal; min: 1\n", "    count: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	for r, row := range AppSpecGenerateSeedRows(bp.Entities[0], 5, nil) {
		num := string(rune('0' + r))
		if want := 10 + int(appSpecSeedHash("taskspoints"+num)%90); row["points"] != want {
			t.Errorf("row %d points = %v, want %d", r+1, row["points"], want)
		}
		if want := math.Round((5+float64(appSpecSeedHash("tasksprice"+num)%9950)/10)*100) / 100; row["price"] != want {
			t.Errorf("row %d price = %v, want %v", r+1, row["price"], want)
		}
	}
}

func TestSeedRefusesWhatTheFirstStartRefuses(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	for _, tc := range []struct{ name, entity, fields, seed, want string }{
		{"count, required date", "", "      - name: due; type: date; required: true\n", "    count: 4\n", `no value for the required field "due"`},
		{"count, required timestamp", "", "      - name: at; type: timestamp; required: true\n", "    count: 4\n", `no value for the required field "at"`},
		{"count, required json", "", "      - name: specs; type: json; required: true\n", "    count: 4\n", `no value for the required field "specs"`},
		{"count, required pattern", "", "      - name: sku; type: string; required: true; pattern: \"^[A-Z]{3}$\"\n", "    count: 4\n", `the required field "sku"`},
		{"count, no room for a unique int", "", "      - name: slot; type: int; required: true; unique: true; min: 1; max: 3\n", "    count: 4\n", `no unused value left for "slot" on row 4`},
		{"count, unique index", "    indices:\n      - columns: [kind]; unique: true\n", "      - name: kind; type: enum; values: [a, b]; required: true\n", "    count: 3\n", `no unused value left for "kind"`},
		{"count, unique value a written row holds", "", "      - name: slot; type: int; required: true; unique: true; min: 1; max: 1\n", "    count: 1\n    rows:\n      - title: One; slot: 1\n", `it repeats row 1`},
		{"required field left out", "", "", "    rows:\n      - title: One\n      - id: 00000000-0000-4000-8000-000000000001\n", `seed row 2 for entity "tasks" stores no value in the required field "title"`},
		{"null over a default", "", "      - name: level; type: string; required: true; default: low\n", "    rows:\n      - title: One; level: null\n", `required field "level"`},
		{"required read-only field", "", "      - name: code; type: string; required: true; read_only: true\n", "    rows:\n      - title: One; code: a\n", "give it a default"},
		{"key left out", "    primary_key: [code]\n", "      - name: code; type: string\n", one, `required field "code"`},
		{"unique value twice", "", "      - name: code; type: string; unique: true\n", "    rows:\n      - title: One; code: a\n      - title: Two; code: a\n", `rows 1 and 2 for entity "tasks" hold the same "code"`},
		{"unique default of a read-only field", "", "      - name: code; type: string; unique: true; read_only: true; default: x\n", "    rows:\n      - title: One; code: a\n      - title: Two; code: b\n", `hold the same "code"`},
		{"unique state left out twice", "    states:\n      field: step\n      initial: [open]\n", "      - name: step; type: enum; values: [open, done]; unique: true\n", "    rows:\n      - title: One\n      - title: Two\n", `hold the same "step"`},
		{"key twice", "    primary_key: [code]\n", "      - name: code; type: int\n", "    rows:\n      - title: One; code: 1\n      - title: Two; code: 1\n", `hold the same "code"`},
		{"date in words", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: tomorrow\n", "valid date"},
		{"date and time in a date", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: \"2026-01-15T12:00:00Z\"\n", "valid date"},
		{"day in a timestamp", "", "      - name: at; type: timestamp\n", "    rows:\n      - title: One; at: \"2026-01-15\"\n", "RFC 3339"},
		{"json that is not JSON", "", "      - name: specs; type: json\n", "    rows:\n      - title: One; specs: hello\n", "valid JSON"},
		{"decimal digits", "", "      - name: price; type: decimal\n", "    rows:\n      - title: One; price: \"1.23456\"\n", "4 digits"},
		{"decimal over max", "", "      - name: price; type: decimal; max: 10\n", "    rows:\n      - title: One; price: 11\n", "at most 10"},
		{"image by storage key", "", "      - name: pic; type: image\n", "    rows:\n      - title: One; pic: a.png\n", "Use an http or https URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed))
			assertErrContains(t, err, tc.name, tc.want)
		})
	}
}

func TestSeedAcceptsWhatTheFirstStartAccepts(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	hook := "hooks:\n  - id: fill-task; entity: tasks; when: before_create; handler: fillTaskHook\n"
	const states, status = "    states:\n      field: status\n      initial: [open]\n", "      - name: status; type: enum; values: [open, done]; required: true"
	for _, tc := range []struct{ name, entity, fields, seed string }{
		{"state that starts at initial", states, status + "\n", one},
		{"read-only state with count", states, status + "; read_only: true\n", "    count: 3\n"},
		{"hidden state with count", states, status + "; hidden: true\n", "    count: 3\n"},
		{"default", "", "      - name: level; type: string; required: true; default: low\n", one},
		{"read-only default", "", "      - name: level; type: string; required: true; read_only: true; default: low\n", one},
		{"auto_generate", "", "      - name: code; type: uuid; required: true; auto_generate: uuid\n", one},
		{"lone integer key", "    primary_key: [code]\n", "      - name: code; type: int\n", one},
		{"hook fills the field", "", "      - name: due; type: date; required: true\n", "    count: 3\n    rows:\n      - title: One\n" + hook},
		{"optional date with count", "", "      - name: due; type: date\n", "    count: 3\n"},
		{"blank unique values", "", "      - name: due; type: date; unique: true\n      - name: code; type: string; unique: true\n", "    rows:\n      - title: One; due: \"\"\n      - title: Two; due: \"\"\n"},
		{"unique value the app skips", "", "      - name: code; type: string; unique: true; hidden: true\n      - name: slug; type: string; unique: true; read_only: true\n", "    rows:\n      - title: One; code: a; slug: a\n      - title: Two; code: a; slug: a\n"},
		{"midnight as a date", "", "      - name: due; type: date\n", "    rows:\n      - title: One; due: \"2026-01-15T00:00:00Z\"\n"},
		{"timestamp without a zone", "", "      - name: at; type: timestamp\n", "    rows:\n      - title: One; at: \"2026-01-15T10:00\"\n      - title: Two; at: \"2026-01-15T10:00:05\"\n"},
		{"json and image", "", "      - name: specs; type: json\n      - name: pic; type: image; required: true\n", "    rows:\n      - title: One; specs: '{\"a\": 1}'; pic: \"https://example.com/a.png\"\n      - title: Two; specs: [1, 2]; pic: \"http://example.com/a.png\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed)); err != nil {
				t.Fatalf("validate refused valid seed: %v", err)
			}
		})
	}
}

func TestSeedOfOwnedRowsNeedsAnAdmin(t *testing.T) {
	const auth, email, password = "  auth:\n    enabled: true\n", "    seed_email: a@example.com\n", "    seed_password: seed-pw-123\n" // not-a-secret: test fixture
	for _, tc := range []struct {
		name, app string
		missing   []string
	}{
		{"auth off", "", []string{"app.auth.enabled", "app.admin.seed_email", "app.admin.seed_password"}},
		{"auth off, admin set", "  admin:\n" + email + password, []string{"app.auth.enabled"}},
		{"no admin", auth, []string{"app.admin.seed_email", "app.admin.seed_password"}},
		{"admin without a password", auth + "  admin:\n    enabled: true\n" + email, []string{"app.admin.seed_password"}},
		{"admin", auth + "  admin:\n" + email + password, nil},
	} {
		checkOwnedSeedAdminCase(t, tc.name, tc.app, tc.missing)
	}
	fragment := strings.TrimPrefix(seedBootSpec("    owner_field: owner_id\n", "", "    count: 2\n"), "app:\n  name: Demo\n  module: example.com/demo\n")
	if _, err := validateSeedSpec(t, fragment); err != nil {
		t.Errorf("validate judged fragment by absent app settings: %v", err)
	}
}

func checkOwnedSeedAdminCase(t *testing.T, name, appYAML string, missing []string) {
	t.Helper()
	for _, seed := range []string{"    rows:\n      - title: One\n", "    count: 2\n", ""} {
		spec := strings.Replace(seedBootSpec("    owner_field: owner_id\n", "", seed), "entities:\n", appYAML+"entities:\n", 1)
		_, err := validateSeedSpec(t, spec)
		if len(missing) == 0 {
			if err != nil {
				t.Errorf("%s: validate refused valid owned seed: %v", name, err)
			}
			continue
		}
		assertErrContains(t, err, name, `seed for entity "tasks"`, "Set "+strings.Join(missing, ", ")+",")
	}
}

func TestSeedVerdictMatchesTheFirstStart(t *testing.T) {
	for _, engine := range []struct {
		driver string
		open   func(*testing.T) *sql.DB
	}{
		{"sqlite", func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }},
		{"postgres", pgtest.DB},
	} {
		t.Run(engine.driver, func(t *testing.T) { checkSeedFirstStartMatrix(t, engine.driver, engine.open) })
	}
}

func checkSeedFirstStartMatrix(t *testing.T, driver string, open func(*testing.T) *sql.DB) {
	t.Helper()
	for _, tc := range []struct{ name, field, first, second string }{
		{"text under min", "type: int; min: 10", `"5"`, "12"},
		{"text over max", "type: int; max: 10", `"7"`, `"11"`},
		{"text inside the bounds", "type: int; min: 10; max: 20", `"10"`, `"20"`},
		{"dots in an image address", "type: image", "https://example.com/a.png", "https://example.com/../b.png"},
		{"dots in a file name", "type: file", "https://example.com/a.png", "https://example.com/a..b.png"},
		{"backslash in an image address", "type: image", "https://example.com/a.png", `'https://example.com/a\b.png'`},
		{"plain image addresses", "type: image; unique: true", "https://example.com/a.png", "HTTPS://example.com/b.png"},
		{"decimal with a zero", "type: decimal; unique: true", "1", `"1.0"`},
		{"decimal with an exponent", "type: decimal; unique: true", `"1e1"`, `"+10.00"`},
		{"decimals apart", "type: decimal; unique: true", `"1.0"`, `"1.01"`},
		{"decimal of many digits", "type: decimal", "1", `"1234567890123.4567"`},
		{"float and whole number", "type: float; unique: true", "1000000", "1000000.0"},
		{"floats apart", "type: float; unique: true", "1", "1.5"},
		{"whole numbers a float would merge", "type: int; unique: true", "9007199254740993", `"9007199254740992"`},
		{"bool as a number", "type: bool; unique: true", "true", "1"},
		{"bool as text", "type: bool; unique: true", "false", `"False"`},
		{"bools apart", "type: bool; unique: true", "true", "false"},
		{"midnight and a date", "type: date; unique: true", `"2026-01-15"`, `"2026-01-15T00:00:00Z"`},
		{"dates apart", "type: date; unique: true", `"2026-01-15"`, `"2026-01-16"`},
		{"one moment in two zones", "type: timestamp; unique: true", `"2026-01-15T10:00"`, `"2026-01-15T12:00:00+02:00"`},
		{"moments apart", "type: timestamp; unique: true", `"2026-01-15T10:00"`, `"2026-01-15T10:00:01Z"`},
		{"text in two cases", "type: string; unique: true", "a", "A"},
		{"text that reads as numbers", "type: string; unique: true", `"1"`, `"1.0"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := strings.Replace(seedBootSpec("", "      - name: v; "+tc.field+"\n",
				"    rows:\n      - title: One; v: "+tc.first+"\n      - title: Two; v: "+tc.second+"\n"),
				"entities:\n", "  db:\n    driver: "+driver+"\n    url: demo.db\nentities:\n", 1)
			bp, refused := validateSeedSpec(t, spec)
			if started := seedFirstStart(t, open(t), bp); (refused == nil) != (started == nil) {
				t.Errorf("validate says %v, first start says %v", refused, started)
			}
		})
	}
}

func seedFirstStart(t *testing.T, db *sql.DB, bp AppSpec) error {
	t.Helper()
	cfg, err := bp.Entities[0].Config()
	if err != nil {
		t.Fatal(err)
	}
	a := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	a.Entity(bp.Entities[0].Name, cfg)
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatal(err)
	}
	ch, err := a.CrudHandler(bp.Entities[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range bp.Seed[0].Rows {
		if bp.Entities[0].Fields[1].Type == "decimal" {
			row["v"] = AppSpecDecimalLiteral(row["v"])
		}
		if _, err := ch.CreateOne(context.Background(), row); err != nil {
			return err
		}
	}
	return nil
}
