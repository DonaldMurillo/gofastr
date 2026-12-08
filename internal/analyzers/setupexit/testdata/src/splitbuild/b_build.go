package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

func buildApp() (*framework.App, string, error) {
	os.Remove("pid") // want `os.Remove drops the error it returns`
	return &framework.App{}, ":8080", nil
}
