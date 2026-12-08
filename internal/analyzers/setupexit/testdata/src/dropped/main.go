package main

import (
	"bytes"
	"fmt"
	"io"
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
	return &framework.App{}, ":8080", nil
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
