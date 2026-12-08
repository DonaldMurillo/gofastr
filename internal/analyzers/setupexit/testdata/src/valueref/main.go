package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

// main takes MainFunc as a value.
func main() {
	run := framework.MainFunc
	run(build)
}

func build() (*framework.App, string, error) {
	os.Exit(1) // want `os.Exit outside func main`
	return nil, "", nil
}
