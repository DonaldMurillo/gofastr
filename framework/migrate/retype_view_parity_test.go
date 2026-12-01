package migrate_test

import (
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func TestRetypeKeepsDependentViewsParity(t *testing.T) {
	views := []migrate.View{
		{Name: "qty_v", Select: "SELECT id, n FROM qty", DependsOn: []string{"qty"}},
		{Name: "qty_vv", Select: "SELECT id, n FROM qty_v", DependsOn: []string{"qty_v"}},
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d,
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Views: views},
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: views},
		)
		fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 7)`)
		for _, v := range []string{"qty_v", "qty_vv"} {
			var n int
			if err := db.QueryRow(`SELECT n FROM ` + v + ` WHERE id = 'r'`).Scan(&n); err != nil || n != 7 {
				t.Fatalf("%s after the retype: n = %d, %v; want 7", v, n, err)
			}
		}
	})
}
