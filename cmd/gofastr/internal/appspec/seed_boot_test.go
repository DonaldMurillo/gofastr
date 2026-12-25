package appspec

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// seedBootSpec builds a spec whose list items are written on one line, their keys apart by "; ".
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
	bp, err := decodeSpecString(t, spec)
	if err != nil {
		t.Fatalf("decode: %v\n%s", err, spec)
	}
	return bp, ValidateAppSpec(bp)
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
		t.Fatalf("validate refused a seed count whose fields all have a value that fits: %v", err)
	}
	fields, err := AppSpecEntityFields(bp.Entities[0])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]map[any]int{"rank": {}, "slot": {}, "code": {}, "ref": {}, "flag": {}}
	for i, row := range AppSpecGenerateSeedRows(bp.Entities[0], 60, nil) {
		row["price"] = AppSpecDecimalLiteral(row["price"])
		if res := schema.ValidateAll(schema.Schema{Fields: fields}, row); !res.Valid {
			t.Fatalf("the app refuses generated row %d %v: %v", i+1, row, res.Errors)
		}
		for col, rows := range seen {
			if v, ok := row[col]; ok {
				rows[v]++
			}
		}
	}
	for col, want := range map[string]int{"rank": 60, "slot": 60, "code": 60, "ref": 60, "flag": 2} {
		if len(seen[col]) != want {
			t.Errorf("unique column %s holds %d different values, want %d", col, len(seen[col]), want)
		}
	}
	if seen["flag"][true] != 1 || seen["flag"][false] != 1 {
		t.Errorf("the optional unique flag repeats: %v", seen["flag"])
	}
}

// gofastr pack finds a count seed by generating its rows again, so a value
// that already fits its field must stay the one earlier releases generated.
func TestSeedCountKeepsValuesThatFit(t *testing.T) {
	bp, err := validateSeedSpec(t, seedBootSpec("", `      - name: points; type: int; min: 0; max: 500
      - name: price; type: decimal; min: 1
`, "    count: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	for r, row := range AppSpecGenerateSeedRows(bp.Entities[0], 5, nil) {
		num := string(rune('0' + r))
		if want := 10 + int(appSpecSeedHash("taskspoints"+num)%90); row["points"] != want {
			t.Errorf("row %d points = %v, want %d", r+1, row["points"], want)
		}
		want := math.Round((5+float64(appSpecSeedHash("tasksprice"+num)%9950)/10)*100) / 100
		if row["price"] != want {
			t.Errorf("row %d price = %v, want %v", r+1, row["price"], want)
		}
	}
}

func TestSeedRefusesWhatTheFirstStartRefuses(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	cases := []struct{ name, entity, fields, seed, want string }{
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestSeedAcceptsWhatTheFirstStartAccepts(t *testing.T) {
	const one = "    rows:\n      - title: One\n"
	hook := "hooks:\n  - id: fill-task; entity: tasks; when: before_create; handler: fillTaskHook\n"
	const states, status = "    states:\n      field: status\n      initial: [open]\n", "      - name: status; type: enum; values: [open, done]; required: true"
	cases := []struct{ name, entity, fields, seed string }{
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedBootSpec(tc.entity, tc.fields, tc.seed)); err != nil {
				t.Fatalf("validate refused a seed the app takes: %v", err)
			}
		})
	}
}

// The generated seed runs as the admin the app creates, so rows that belong
// to a user need that admin.
func TestSeedOfOwnedRowsNeedsAnAdmin(t *testing.T) {
	const auth, email, password = "  auth:\n    enabled: true\n", "    seed_email: a@example.com\n", "    seed_password: seed-pw-123\n" // not-a-secret: test fixture
	cases := []struct {
		name, app string
		missing   []string
	}{
		{"auth off", "", []string{"app.auth.enabled", "app.admin.seed_email", "app.admin.seed_password"}},
		{"auth off, admin set", "  admin:\n" + email + password, []string{"app.auth.enabled"}},
		{"no admin", auth, []string{"app.admin.seed_email", "app.admin.seed_password"}},
		{"admin without a password", auth + "  admin:\n    enabled: true\n" + email, []string{"app.admin.seed_password"}},
		{"admin", auth + "  admin:\n" + email + password, nil},
	}
	for _, tc := range cases {
		for _, seed := range []string{"    rows:\n      - title: One\n", "    count: 2\n", ""} {
			spec := strings.Replace(seedBootSpec("    owner_field: owner_id\n", "", seed), "entities:\n", tc.app+"entities:\n", 1)
			_, err := validateSeedSpec(t, spec)
			if len(tc.missing) == 0 {
				if err != nil {
					t.Errorf("%s: validate refused a seed that runs as the admin: %v", tc.name, err)
				}
				continue
			}
			want := `seed for entity "tasks"`
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Set "+strings.Join(tc.missing, ", ")+",") {
				t.Errorf("%s: validate error = %v, want %q and the settings %v", tc.name, err, want, tc.missing)
			}
		}
	}
	fragment := strings.TrimPrefix(seedBootSpec("    owner_field: owner_id\n", "", "    count: 2\n"), "app:\n  name: Demo\n  module: example.com/demo\n")
	if _, err := validateSeedSpec(t, fragment); err != nil {
		t.Errorf("validate judged a fragment by app settings it does not hold: %v", err)
	}
}

// Validate judged a seed value by its spelling where the app judges what it
// stores: a whole number written as text skipped min and max, "1.0" beside 1
// passed as two values of a unique column, and an address with ".." in it
// passed as an image. The first start refused each, on both engines. Every
// case writes its rows the way the generated app does and asks for the same
// answer from both.
func TestSeedVerdictMatchesTheFirstStart(t *testing.T) {
	engines := []struct {
		driver string
		open   func(*testing.T) *sql.DB
	}{
		{"sqlite", func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }},
		{"postgres", pgtest.DB},
	}
	for _, engine := range engines {
		t.Run(engine.driver, func(t *testing.T) {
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
						"entities:\n", "  db:\n    driver: "+engine.driver+"\n    url: demo.db\nentities:\n", 1)
					bp, refused := validateSeedSpec(t, spec)
					if started := seedFirstStart(t, engine.open(t), bp); (refused == nil) != (started == nil) {
						t.Errorf("validate says %v, the first start says %v", refused, started)
					}
				})
			}
		})
	}
}

// seedFirstStart creates bp's seed rows as the generated app's first start
// does and returns the create that failed.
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
