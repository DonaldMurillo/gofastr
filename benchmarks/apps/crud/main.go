// crud is the typical entity-CRUD shape: one entity backed by SQLite,
// auto-migrate, full CRUD routes. Represents a "small REST API" deployment.
//
// Listens on $PORT (default :18081).
package main

import (
	"database/sql"
	"log"
	"os"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func main() {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(1)

	app := framework.NewApp(framework.WithDB(db))
	//gofastr:allow(GOFASTR1702) benchmark app intentionally serves anonymous CRUD on an in-memory SQLite table
	app.Entity("posts", framework.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "body", Type: schema.Text},
			{Name: "status", Type: schema.String, Default: "draft"},
		},
		Exposure: &framework.ExposureConfig{Public: true},
	})

	// No manual /healthz: App.Start auto-mounts GET /healthz
	// (framework/health.go registerHealthEndpoints), and a second
	// registration here collides at the router and panics before the
	// listener binds. The resource runner's readiness probe is covered.

	addr := ":" + getEnv("PORT", "18081")
	log.Printf("crud listening on %s", addr)
	if err := app.Start(addr); err != nil {
		log.Fatal(err)
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
