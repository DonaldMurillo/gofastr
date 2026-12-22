package main

import (
	"database/sql"
	_ "embed"
	"log"
	"net/http"
	"os"

	"localfirst/notes"
	"localfirst/sync"

	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

//go:embed register.js
var register []byte

func main() {
	db, err := sql.Open("sqlite3", os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	app := notes.Build(db, "0123456789abcdef0123456789abcdef", "the server", uihost.WithExtraScripts(uihost.ScriptURL("/register.js", register)))
	sync.Serve(app, db, "notes")
	app.Router().Get("/register.js", uihost.ScriptHandler(register))
	file := func(route, path, ctype string) {
		app.Router().Get(route, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'")
			http.ServeFile(w, r, path)
		}))
	}
	file("/local-worker.js", "web/local-worker.js", "text/javascript")
	file("/local/wasm_exec.js", "web/wasm_exec.js", "text/javascript")
	file("/local/app.wasm", "web/app.wasm", "application/wasm")
	log.Fatal(app.Start(os.Args[1]))
}
