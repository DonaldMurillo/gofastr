package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

// A main that builds an App but serves it some other way is not checked.
func main() {
	_ = framework.NewApp()
	run()
}

func run() { os.Exit(1) }
