package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func parseAssuranceArgs(args []string) (target string, asJSON, ok bool) {
	for _, arg := range args {
		switch {
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "-"):
			return "", false, false
		case target != "":
			return "", false, false
		default:
			target = arg
		}
	}
	return target, asJSON, true
}

func assurance(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	target, asJSON, ok := parseAssuranceArgs(args)
	if !ok {
		fmt.Fprintln(stderr, "usage: primitives assurance [id] [--json]")
		return 2
	}
	rep, found := c.Assurance(target)
	if !found {
		fmt.Fprintf(stderr, "primitives: unknown north star or primitive %q\n", target)
		return 2
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		return 0
	}
	printAssurance(stdout, rep)
	return 0
}

func printAssurance(w io.Writer, rep primitives.AssuranceReport) {
	fmt.Fprintf(w, "assurance (%s): %d invariants\n", rep.Target, rep.Total)
	fmt.Fprintf(w, "  formal:   %d\n", rep.Formal)
	fmt.Fprintf(w, "  property: %d\n", rep.Property)
	fmt.Fprintf(w, "  example:  %d\n", rep.Example)
	fmt.Fprintf(w, "  judged:   %d\n", rep.Judged)
	fmt.Fprintf(w, "  invariants with kind: exhaustive=%d, analyzer=%d, contract=%d, property=%d, model=%d, test=%d\n",
		rep.ByKind[primitives.KindExhaustive],
		rep.ByKind[primitives.KindAnalyzer],
		rep.ByKind[primitives.KindContract],
		rep.ByKind[primitives.KindProperty],
		rep.ByKind[primitives.KindModel],
		rep.ByKind[primitives.KindTest],
	)
}
