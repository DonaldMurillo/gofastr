package migrate_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func qtyEntity(f schema.Field) *entity.Entity {
	return entity.Define("qty", entity.EntityConfig{
		Table:      "qty",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, f},
		PrimaryKey: []string{"id"},
	}.WithTimestamps(false))
}

// A Postgres text→integer retype converts rows with USING, but a text
// default on the column cannot be cast automatically, so the ALTER
// failed. The default is dropped for the retype and the declared one set
// after it; the rollback converts back.
func TestPGRetypeTextToIntWithDefault(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	d := migrate.DialectPostgres
	migs := genChain(t, db, d,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String, Default: "0"})}},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int, Default: 5})}},
	)
	fkExec(t, db, `INSERT INTO qty (id) VALUES ('r')`)
	var n int
	if err := db.QueryRow(`SELECT n FROM qty WHERE id = 'r'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("default after retype = %d, want the declared 5", n)
	}
	genDown(t, db, d, migs)
	var typ string
	if err := db.QueryRow(`SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'qty' AND column_name = 'n'`).Scan(&typ); err != nil {
		t.Fatal(err)
	}
	if typ != "text" {
		t.Fatalf("type after rollback = %s, want text", typ)
	}
	fkExec(t, db, `INSERT INTO qty (id) VALUES ('after-down')`)
	var restored string
	if err := db.QueryRow(`SELECT n FROM qty WHERE id = 'after-down'`).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "0" {
		t.Fatalf("default after rollback = %q, want original %q", restored, "0")
	}
}

func TestPGRetypeCastAndDownDefaultGeneration(t *testing.T) {
	cases := []retypeCastCase{
		{
			name:     "text with default to int with default restores original default on down",
			from:     schema.Field{Name: "n", Type: schema.String, Default: "0"},
			to:       schema.Field{Name: "n", Type: schema.Int, Default: 5},
			wantUp:   []string{"DROP DEFAULT", "USING n::BIGINT", "SET DEFAULT 5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT", "SET DEFAULT '0'"},
		},
		{
			name:     "text without default to int with default drops default on down",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Int, Default: 5},
			wantUp:   []string{"DROP DEFAULT", "USING n::BIGINT", "SET DEFAULT 5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT"},
			noDown:   []string{"SET DEFAULT"},
		},
		{
			name:     "text to bool",
			from:     schema.Field{Name: "n", Type: schema.String, Default: "true"},
			to:       schema.Field{Name: "n", Type: schema.Bool, Default: false},
			wantUp:   []string{"DROP DEFAULT", "USING n::BOOLEAN", "SET DEFAULT FALSE"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT", "SET DEFAULT 'true'"},
		},
		{
			name:     "text to float",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Float, Default: 1.5},
			wantUp:   []string{"DROP DEFAULT", "USING n::DOUBLE PRECISION", "SET DEFAULT 1.5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT"},
		},
		{
			name:     "text to decimal",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Decimal},
			wantUp:   []string{"DROP DEFAULT", "USING n::DECIMAL(19,4)"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to timestamp",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Timestamp},
			wantUp:   []string{"DROP DEFAULT", "USING n::TIMESTAMPTZ"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to date",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Date},
			wantUp:   []string{"DROP DEFAULT", "USING n::DATE"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to jsonb",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.JSON},
			wantUp:   []string{"DROP DEFAULT", "USING n::JSONB"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "int to bool and back",
			from:     schema.Field{Name: "n", Type: schema.Int, Default: 1},
			to:       schema.Field{Name: "n", Type: schema.Bool, Default: true},
			wantUp:   []string{"DROP DEFAULT", "USING (n <> 0)", "SET DEFAULT TRUE"},
			wantDown: []string{"DROP DEFAULT", "USING n::int::BIGINT", "SET DEFAULT 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRetypeCastCase(t, tc)
		})
	}
}

type retypeCastCase struct {
	name     string
	from     schema.Field
	to       schema.Field
	wantUp   []string
	wantDown []string
	noDown   []string
}

func assertRetypeCastCase(t *testing.T, tc retypeCastCase) {
	t.Helper()
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{qtyEntity(tc.from)}}, migrate.SchemaSnapshot{}, migrate.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	up, down, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{qtyEntity(tc.to)}}, snap, migrate.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	assertSQLParts(t, "up", up, tc.wantUp, nil)
	assertSQLParts(t, "down", down, tc.wantDown, tc.noDown)
}

func assertSQLParts(t *testing.T, label, sql string, want, forbid []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(sql, w) {
			t.Errorf("%s SQL missing %q:\n%s", label, w, sql)
		}
	}
	for _, bad := range forbid {
		if strings.Contains(sql, bad) {
			t.Errorf("%s SQL unexpectedly contains %q:\n%s", label, bad, sql)
		}
	}
}
