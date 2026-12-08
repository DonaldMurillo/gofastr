package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
)

type policy struct{}

func (policy) Grant(role string) error { return nil }

func main() {
	os.Remove("pid") // want `os.Remove drops the error it returns`
	framework.MainFunc(buildApp)
}

func buildApp() (*framework.App, string, error) {
	var p policy
	p.Grant("admin") // want `p.Grant drops the error it returns`
	if err := p.Grant("editor"); err != nil {
		return nil, "", err
	}
	_ = p.Grant("viewer") // an explicit discard is a choice, not a slip
	pair()                // want `pair drops the error it returns`
	var c io.Closer = os.Stdin
	c.Close() // want `c.Close drops the error it returns`
	var in bytes.Buffer
	in.ReadFrom(os.Stdin)     // want `in.ReadFrom drops the error it returns`
	fmt.Errorf("not a print") // want `fmt.Errorf drops the error it returns`
	quiet()
	var s steps
	s.migrate()
	(os.Remove("tmp")) // want `os.Remove drops the error it returns`
	f, _ := os.Create("log")
	fmt.Fprintf(f, "a file write can fail\n") // want `fmt.Fprintf drops the error it returns`
	func() {
		os.Remove("now") // want `os.Remove drops the error it returns`
	}()
	defer func() {
		os.Remove("at return") // want `os.Remove drops the error it returns`
	}()
	go func() {
		os.Remove("beside setup") // a goroutine's error has no way back
	}()
	http.HandleFunc("/hello", hello)
	http.HandleFunc("/inline", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("a handler literal runs later, not in setup"))
	})
	return &framework.App{}, ":8080", nil
}

type steps struct{}

func (steps) migrate() {
	os.Remove("old") // want `os.Remove drops the error it returns`
}

// hello is a handler: setup passes it as a value and never calls it.
func hello(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("ok"))
}

// unreached is called by nothing setup runs.
func unreached() {
	os.Remove("x")
}

func pair() (int, error) { return 0, nil }

func quiet() {
	fmt.Println("fmt print errors have nowhere to go")
	fmt.Fprintf(os.Stderr, "nor here\n")
	var sb strings.Builder
	sb.WriteString("a Builder write never fails")
	var buf bytes.Buffer
	buf.WriteString("nor does a Buffer write")
	defer os.Remove("a deferred call is not a call statement")
	firstErr()
	noErr()
}

func firstErr() (error, int) { return nil, 0 }

func noErr() int { return 0 }
