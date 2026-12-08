package lib

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

// Only package main is checked.
func main() { framework.MainFunc(nil) }

func helper() { os.Exit(1) }
