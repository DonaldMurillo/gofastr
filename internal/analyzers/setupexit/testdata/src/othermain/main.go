package main

import (
	"os"

	"other"
)

// A Main or MainFunc from another package is not the framework's.
func main() {
	other.MainFunc(build)
}

func build() (*other.App, string, error) {
	os.Exit(1)
	return nil, "", nil
}
