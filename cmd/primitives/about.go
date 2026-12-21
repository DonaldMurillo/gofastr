package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func listNorthStars(c *primitives.Registry, stdout io.Writer) int {
	for _, ns := range c.NorthStars {
		fmt.Fprintf(stdout, "%s: %s (%d primitives)\n", ns.ID, ns.Summary, coveredCount(c, ns))
	}
	fmt.Fprintf(stdout, "\nNext: %[1]s about <work>, %[1]s show <id>, %[1]s for <path>, or %[1]s list --all\n", c.ToolCommand())
	return 0
}

func coveredCount(c *primitives.Registry, ns *primitives.NorthStar) int {
	n := 0
	for _, p := range c.Primitives {
		if ns.CoversPrimitive(p.ID) {
			n++
		}
	}
	return n
}

func about(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	query := strings.TrimSpace(strings.Join(args, " "))
	if query == "" {
		fmt.Fprintln(stderr, "usage: primitives about <type of work>...")
		return 2
	}
	res := c.About(query)
	if len(res.NorthStars) == 0 && len(res.Primitives) == 0 {
		fmt.Fprintf(stdout, "No north star or primitive matched %q.\n", query)
		if len(c.NorthStars) > 0 {
			fmt.Fprintln(stdout, "\nNorth stars:")
			for _, ns := range c.NorthStars {
				fmt.Fprintf(stdout, "  %s: %s\n", ns.ID, ns.Summary)
			}
		}
		return 0
	}
	printAboutNorthStars(stdout, res.NorthStars)
	printAboutPrimitives(stdout, res.Primitives)
	printAboutDecisions(stdout, res.Decisions)
	printAboutNext(stdout, res, c.ToolCommand())
	return 0
}

func printAboutNorthStars(w io.Writer, matches []primitives.AboutNorthStar) {
	if len(matches) == 0 {
		return
	}
	fmt.Fprintln(w, "NORTH STARS (how we work)")
	for _, m := range matches {
		ns := m.NorthStar
		fmt.Fprintf(w, "\n%s: %s\n", ns.ID, ns.Summary)
		for _, inv := range ns.Invariants {
			fmt.Fprintf(w, "  invariant %s: %s\n", inv.ID, inv.Rule)
			printEnforcers(w, inv)
		}
		for _, d := range ns.Decisions {
			if d.Status == primitives.StatusSuperseded {
				continue
			}
			fmt.Fprintf(w, "  decision %s: %s\n", d.ID, d.Decision)
			for _, r := range d.Rejected {
				fmt.Fprintf(w, "    rejected %s: %s\n", strings.TrimSuffix(r.Option, "."), r.Why)
			}
		}
	}
}

func printAboutPrimitives(w io.Writer, matches []primitives.AboutPrimitive) {
	if len(matches) == 0 {
		return
	}
	fmt.Fprintln(w, "\nALREADY BUILT (reuse before building)")
	for _, m := range matches {
		p := m.Primitive
		fmt.Fprintf(w, "  %s: %s", p.ID, p.Summary)
		if len(p.Code) > 0 {
			fmt.Fprintf(w, " [%s]", joinRefs(p.Code, 2))
		}
		fmt.Fprintln(w)
	}
}

func printAboutDecisions(w io.Writer, matches []primitives.AboutDecision) {
	if len(matches) == 0 {
		return
	}
	fmt.Fprintln(w, "\nEXISTING DECISIONS")
	for _, m := range matches {
		fmt.Fprintf(w, "  %s/%s: %s\n", m.Primitive.ID, m.Decision.ID, m.Decision.Decision)
	}
}

func printAboutNext(w io.Writer, res primitives.AboutResult, command string) {
	var picks []string
	if len(res.NorthStars) > 0 {
		picks = append(picks, command+" show "+res.NorthStars[0].NorthStar.ID)
	}
	if len(res.Primitives) > 0 {
		picks = append(picks, command+" show "+res.Primitives[0].Primitive.ID)
	}
	if len(picks) > 0 {
		fmt.Fprintf(w, "\nNext: %s, or %s for <path>\n", strings.Join(picks, ", "), command)
	}
}

func joinRefs(refs []primitives.Ref, limit int) string {
	n := min(len(refs), limit)
	parts := make([]string, 0, n)
	for i := range n {
		parts = append(parts, refs[i].Value)
	}
	if len(refs) > limit {
		parts = append(parts, fmt.Sprintf("+%d more", len(refs)-limit))
	}
	return strings.Join(parts, ", ")
}

func printNorthStar(c *primitives.Registry, w io.Writer, ns *primitives.NorthStar) {
	fmt.Fprintf(w, "\nnorthstar %s: %s\n", ns.ID, ns.Summary)
	for _, ref := range ns.When {
		fmt.Fprintf(w, "  when: %s\n", ref.Value)
	}
	for _, inv := range ns.Invariants {
		fmt.Fprintf(w, "  invariant %s: %s\n", inv.ID, inv.Rule)
		printEnforcers(w, inv)
		for _, ref := range inv.Applies {
			fmt.Fprintf(w, "    applies: %s\n", ref.Value)
		}
	}
	for _, d := range ns.Decisions {
		status := ""
		if d.Status == primitives.StatusSuperseded {
			status = " (superseded by " + d.SupersededBy + ")"
		}
		fmt.Fprintf(w, "  decision %s%s: %s\n", d.ID, status, d.Decision)
		for _, r := range d.Rejected {
			fmt.Fprintf(w, "    rejected %s: %s\n", strings.TrimSuffix(r.Option, "."), r.Why)
		}
		if d.RevisitIf != "" {
			fmt.Fprintf(w, "    revisit if: %s\n", d.RevisitIf)
		}
	}
	for _, ref := range ns.Covers {
		if p := c.Primitive(ref.Value); p != nil {
			fmt.Fprintf(w, "  covers %s: %s\n", p.ID, p.Summary)
		}
	}
}

func printNorthStarRefs(c *primitives.Registry, w io.Writer, file string) {
	stars := c.NorthStarsForFile(file)
	if len(stars) == 0 {
		return
	}
	ids := make([]string, 0, len(stars))
	for _, ns := range stars {
		ids = append(ids, ns.ID)
	}
	fmt.Fprintf(w, "\nNorth stars: %s (run `%s show <id>` for how we work here)\n", strings.Join(ids, ", "), c.ToolCommand())
}
