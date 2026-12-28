package main

import (
	"log"

	"github.com/DonaldMurillo/gofastr/framework"
)

// framework.Main hands off too.
func main() {
	framework.Main(build(), ":8080")
}

func build() *framework.App {
	log.Fatal("x") // want `log.Fatal outside func main`
	return nil
}
