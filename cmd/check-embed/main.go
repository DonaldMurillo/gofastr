// Command check-embed fails when an embed.Surface's screen renders a component
// whose ClientJS calls G.serverAction.
//
//	go run ./cmd/check-embed             # scans ./...
//	go run ./cmd/check-embed ./pkg/...   # scans the given patterns
//
// It exits 0 when clean, 1 on a finding or a blocking note, and 2 when a
// package fails to load.
package main

import (
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/cmd/check-embed/embedcheck"
)

func main() {
	findings, unresolved, fset, err := embedcheck.CheckAll(os.Args[1:]...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(2)
	}
	if !embedcheck.Verdict(os.Stderr, findings, unresolved, fset, false) {
		os.Exit(1)
	}
	if len(unresolved) > 0 {
		fmt.Printf("  ✓ no embeddable surface registers a server action (%d place(s) not statically followable: see above)\n", len(unresolved))
		return
	}
	fmt.Println("  ✓ no embeddable surface registers a server action")
}
