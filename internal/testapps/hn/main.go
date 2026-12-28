// Package main is a Hacker News reader in the HNPWA shape, over a
// synthetic dataset seeded into SQLite. Its pages are framework/ui
// components under the app's own top bar (hnheader, an owned style
// sheet); the app ships no other CSS.
//
//	go run ./internal/testapps/hn    # :8098, or $PORT; data in ./hn.db, or $HN_DB
package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const defaultAddr = ":8098"

func main() {
	path := os.Getenv("HN_DB")
	if path == "" {
		path = "hn.db"
	}
	app, err := buildApp(path)
	if err != nil {
		log.Fatal(err)
	}
	addr, err := isolation.ListenAddr(".", defaultAddr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("hn listening on http://localhost%s", addr)
	if err := app.Start(addr); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func buildApp(dbPath string) (*framework.App, error) {
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, err
	}
	app := framework.NewApp(
		framework.WithDB(db),
		framework.WithConfig(framework.AppConfig{Name: "hn", Compression: true}),
	)
	registerEntities(app)
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		db.Close()
		return nil, err
	}
	st, err := newStore(app)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := st.seed(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	host := uihost.New(buildSite(st),
		uihost.WithNotFoundScreen(&notFoundScreen{}),
		uihost.WithNoLiveChannel(),
	)
	app.Use(host.RouteMatchMiddleware())
	app.Mount(host)
	return app, nil
}
