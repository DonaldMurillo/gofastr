package main

import (
	"fmt"
	. "os"

	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	framework.MainFunc(buildApp)
}

func buildApp() (*framework.App, string, error) {
	fmt.Fprintln(Stdout, "a dot-imported standard stream is exempt too")
	fmt.Fprintln(Stderr, "and so is this one")
	f, _ := Create("log")
	fmt.Fprintln(f, "a file is not") // want `fmt.Fprintln drops the error it returns`
	return &framework.App{}, ":8080", nil
}
