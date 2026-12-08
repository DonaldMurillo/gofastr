package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

// main reaches MainFunc through a helper.
func main() { serve() }

func serve() { framework.MainFunc(build) }

func build() (*framework.App, string, error) {
	os.Exit(1) // want `os.Exit outside func main`
	return nil, "", nil
}
