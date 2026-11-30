package crud

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func TestDialectProbesReadTheBannerAlike(t *testing.T) {
	banners := []struct {
		banner string
		pg     bool
	}{
		{"PostgreSQL 16.2 on x86_64-pc-linux-gnu", true},
		{"postgresql 15.1", true},
		{"EnterpriseDB 16.1 (PostgreSQL compatible)", true},
		{"3.45.1", false},
		{"MySQL 8.0.36", false},
	}
	for _, b := range banners {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			mock.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(b.banner))
		}
		got := map[string]bool{"query.IsPostgres": query.IsPostgres(db)}
		d, err := migrate.DetectDialectStrictContext(context.Background(), db)
		if err != nil {
			t.Fatalf("%q: migrate probe: %v", b.banner, err)
		}
		got["migrate.DetectDialectStrictContext"] = d == migrate.DialectPostgres
		pg, certain := probeDialect(context.Background(), db)
		got["crud.probeDialect"] = pg && certain
		for site, pg := range got {
			if pg != b.pg {
				t.Errorf("%s(%q) = Postgres %v, want %v", site, b.banner, pg, b.pg)
			}
		}
		db.Close()
	}
}
