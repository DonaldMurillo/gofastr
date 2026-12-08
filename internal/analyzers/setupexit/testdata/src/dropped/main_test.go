package main

import (
	"os"
	"testing"
)

func TestDrop(t *testing.T) {
	os.Remove("tests may drop errors")
}
