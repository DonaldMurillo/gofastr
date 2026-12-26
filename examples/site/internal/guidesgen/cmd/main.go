package main

import (
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/examples/site/internal/guidesgen"
)

func main() {
	sources, err := guidesgen.Extract(".")
	if err != nil {
		fmt.Fprintf(os.Stderr, "guidesgen: %v\n", err)
		os.Exit(1)
	}
	gz, err := guidesgen.EncodeGzip(sources)
	if err != nil {
		fmt.Fprintf(os.Stderr, "guidesgen: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile("guide_sources.json.gz", gz, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "guidesgen: write guide_sources.json.gz: %v\n", err)
		os.Exit(1)
	}
}
