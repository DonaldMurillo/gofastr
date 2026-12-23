package main

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func parseOnlyFlags(fs *flag.FlagSet, args []string, hint string) {
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "%s: unexpected argument %q; %s\n", fs.Name(), fs.Arg(0), hint)
		os.Exit(2)
	}
}

func runFreeze(args []string) int {
	fs := flag.NewFlagSet("kiln freeze", flag.ExitOnError)
	journalPath := fs.String("journal", ".kiln.session.jsonl", "JSONL journal to read")
	dir := fs.String("dir", "build", "target directory for gofastr.yml + world.json")
	diff := fs.Bool("diff", false, "Print a human-readable summary of cumulative world changes; do not write files")
	parseOnlyFlags(fs, args, "name the directory to write with --dir")

	if _, err := os.Stat(*journalPath); err != nil {
		fmt.Fprintf(os.Stderr, "[kiln freeze] journal %s not found: %v\n", *journalPath, err)
		return 1
	}
	entries, err := journal.ReadFile(*journalPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[kiln freeze] read: %s\n", textsafe.ScrubControlBytes(err.Error()))
		return 1
	}

	sess, err := journal.ReplayEntries(entries)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[kiln freeze] replay: %s\n", textsafe.ScrubControlBytes(err.Error()))
		return 1
	}

	if *diff {
		printFreezeDiff(os.Stdout, sess)
		return 0
	}

	if err := freeze.Freeze(sess.World, *dir); err != nil {
		fmt.Fprintf(os.Stderr, "[kiln freeze] write: %s\n", textsafe.ScrubControlBytes(err.Error()))
		return 1
	}

	for _, warning := range freeze.GraduationWarnings(sess.World) {
		fmt.Fprintf(os.Stderr, "[kiln freeze] warning: %s\n", textsafe.ScrubControlBytes(warning))
	}
	entCount := len(sess.World.Entities)
	pageCount := len(sess.World.Pages)
	hookCount := len(sess.World.Hooks)
	routeCount := len(sess.World.Routes)
	fmt.Fprintf(os.Stderr, "[kiln freeze] wrote to %s/\n", *dir)
	fmt.Fprintf(os.Stderr, "  entities: %d  pages: %d  hooks: %d  routes: %d\n",
		entCount, pageCount, hookCount, routeCount)
	fmt.Fprintf(os.Stderr, "  next: `gofastr validate %s/gofastr.yml`, then `gofastr generate app %s/gofastr.yml --out=<app-dir>`\n", *dir, *dir)
	return 0
}

type diffSection struct {
	title string
	lines []string
	size  int
}

func section[T any](title string, items []T, lines func(T) []string) diffSection {
	s := diffSection{title: title, size: len(items)}
	for _, item := range items {
		s.lines = append(s.lines, lines(item)...)
	}
	return s
}

func byName[T any](m map[string]T) []T {
	out := make([]T, 0, len(m))
	for _, name := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[name])
	}
	return out
}

func printFreezeDiff(w io.Writer, sess *journal.Session) {
	wd := sess.World
	line := func(format string, a ...any) {
		fmt.Fprintln(w, textsafe.ScrubControlBytes(fmt.Sprintf(format, a...)))
	}
	line("kiln freeze --diff")
	line("  app: %q (json: %s)", wd.App.Name, cmp.Or(wd.App.JSONCase, "camelCase"))

	edits := []diffSection{
		section("app settings", changedSettings(wd.App), oneLine),
		section("entities", byName(wd.Entities), entityLines),
		section("pages", byName(wd.Pages), pageLine),
		section("nav", wd.Nav, func(n world.NavItem) []string { return navLines("  + ", n) }),
		section("theme", append(tokenLines("", wd.App.Theme), tokenLines("dark ", wd.App.ThemeDark)...), oneLine),
		section("hooks", wd.Hooks, func(h *world.Hook) []string {
			return oneLine(fmt.Sprintf("%s on %s/%s: %s", h.ID, h.Entity, h.When, h.Action.Kind))
		}),
		section("routes", wd.Routes, func(r *world.Route) []string {
			return oneLine(fmt.Sprintf("%s %s: %s", r.Method, r.Path, r.Action.Kind))
		}),
		section("endpoints", wd.Endpoints, func(e *world.EndpointStub) []string {
			return oneLine(fmt.Sprintf("%s %s on %s", e.Method, e.Path, e.Entity))
		}),
		section("seeds", wd.Seeds, func(s *world.Seed) []string {
			return oneLine(fmt.Sprintf("%s [%d rows]", s.Entity, len(s.Rows)+s.Count))
		}),
		section("middleware", wd.Middleware, func(m *world.Middleware) []string { return oneLine(m.Name) }),
		section("middleware stubs", wd.MiddlewareStubs, stubLine),
		section("plugins", wd.Plugins, stubLine),
		section("helpers", wd.Helpers, stubLine),
	}
	edited := wd.App.Name != "" || wd.App.JSONCase != ""
	for _, s := range append(edits, section("plans", byName(sess.Plans), planLine)) {
		if s.size == 0 {
			continue
		}
		edited = edited || s.title != "plans"
		fmt.Fprintln(w)
		line("%s (%d):", s.title, s.size)
		for _, l := range s.lines {
			line("%s", l)
		}
	}
	if !edited {
		fmt.Fprintf(w, "\n(empty world: journal has no world edits)\n")
	}
}

func oneLine(s string) []string { return []string{"  + " + s} }

func changedSettings(app world.AppConfig) []string {
	initial := world.New().App
	var names []string
	for _, s := range []struct {
		name     string
		was, now any
	}{
		{"module", initial.Module, app.Module},
		{"debug_endpoints", initial.DebugEndpoints, app.DebugEndpoints},
		{"db_driver", initial.DBDriver, app.DBDriver},
		{"db_url", initial.DBURL, app.DBURL},
		{"static_dir", initial.StaticDir, app.StaticDir},
		{"output_dir", initial.OutputDir, app.OutputDir},
		{"api_prefix", initial.APIPrefix, app.APIPrefix},
		{"llm_md", initial.LLMMD, app.LLMMD},
		{"auth", initial.Auth, app.Auth},
		{"admin", initial.Admin, app.Admin},
		{"pwa", initial.PWA, app.PWA},
	} {
		if s.was != s.now {
			names = append(names, s.name)
		}
	}
	return names
}

func stubLine(s world.NamedStub) []string { return oneLine(s.Name) }

func tokenLines(prefix string, tokens map[string]string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(tokens)) {
		out = append(out, prefix+name+": "+tokens[name])
	}
	return out
}

func navLines(indent string, n world.NavItem) []string {
	out := []string{fmt.Sprintf("%s%q → %s", indent, n.Label, n.Href)}
	for _, item := range n.Items {
		out = append(out, navLines("    "+indent, item)...)
	}
	return out
}

func entityLines(ent *world.Entity) []string {
	head := fmt.Sprintf("  + %s [%d fields]", ent.Name, len(ent.Fields))
	if ent.SoftDelete {
		head += " soft_delete"
	}
	if ent.MCP {
		head += " mcp"
	}
	out := []string{head}
	for _, f := range ent.Fields {
		out = append(out, fmt.Sprintf("      - %s : %s%s", f.Name, f.Type, fieldFlags(f)))
	}
	return out
}

func fieldFlags(f world.Field) string {
	var flags []string
	if f.Required {
		flags = append(flags, "required")
	}
	if f.Unique {
		flags = append(flags, "unique")
	}
	if f.Default != nil {
		flags = append(flags, fmt.Sprintf("default=%v", f.Default))
	}
	if f.To != "" {
		flags = append(flags, "→"+f.To)
	}
	if len(flags) == 0 {
		return ""
	}
	return " (" + strings.Join(flags, ", ") + ")"
}

func pageLine(page *world.Page) []string {
	return oneLine(fmt.Sprintf("%s: %q [root kind: %s]", page.Path, cmp.Or(page.Title, "(untitled)"), page.Tree.Kind))
}

func planLine(p *journal.Plan) []string {
	status := "proposed"
	if p.Approved {
		status = "approved"
	} else if p.Rejected {
		status = "rejected"
	}
	s := fmt.Sprintf("%s [%s] %d steps", p.PlanID, status, len(p.Steps))
	if len(p.Targets) > 0 {
		s += fmt.Sprintf(", targets: %d", len(p.Targets))
	}
	return oneLine(s)
}
