package main

import (
	"errors"
	"log"
	"os"
	"syscall"

	"github.com/DonaldMurillo/gofastr/framework"
)

type server struct{}

// A method named main is not func main.
func (server) main() {
	os.Exit(2) // want `os.Exit outside func main`
}

func main() {
	if len(os.Args) > 5 {
		log.Fatal("too many") // main's own body may end the process
	}
	defer os.Exit(0)
	defer func() {
		os.Exit(4) // a literal main defers runs as main returns
	}()
	go func() {
		os.Exit(3) // want `os.Exit outside func main`
	}()
	framework.MainFunc(buildApp)
}

func buildApp() (*framework.App, string, error) {
	if err := setup(); err != nil {
		log.Fatalf("setup: %v", err) // want `log.Fatalf outside func main`
	}
	return &framework.App{}, ":8080", nil
}

func setup() error {
	logger := log.Default()
	logger.Fatalln("x") // want `log.Fatalln outside func main`
	syscall.Exit(1)     // want `syscall.Exit outside func main`
	return errors.New("x")
}

var exit = os.Exit // want `os.Exit outside func main`

func allowed() {
	log.Panic("a panic is recovered by MainFunc")
	panic("so is this")
	_ = os.Getenv("HOME") // other os and syscall functions are fine
	_ = syscall.Getpid()
}
