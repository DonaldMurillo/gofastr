package main

import (
	"log"
	"os"
)

// A main that never hands off to framework.Main owns its own exits.
func main() {
	run()
}

func run() {
	log.Fatal("x")
	os.Exit(1)
	os.Remove("x") // nor its dropped errors
}
