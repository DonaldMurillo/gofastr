package main

import "os"

// Only a test refers to MainFunc, so the binary owns its own exits.
func main() { run() }

func run() { os.Exit(1) }
