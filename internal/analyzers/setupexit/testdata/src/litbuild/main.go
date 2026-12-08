package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

// A build function written as a literal is setup code too.
func main() {
	framework.MainFunc(func() (*framework.App, string, error) {
		os.Remove("pid") // want `os.Remove drops the error it returns`
		prepare()
		return &framework.App{}, ":8080", nil
	})
}

func prepare() {
	os.Remove("cache") // want `os.Remove drops the error it returns`
}
