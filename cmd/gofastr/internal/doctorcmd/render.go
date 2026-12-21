package doctorcmd

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const placesShown = 5

func render(r *report, all bool) {
	name := r.Project
	if r.Framework != "" {
		name += " on gofastr " + r.Framework
	}
	cli.Printf("\n"+cli.Bold("GoFastr doctor")+": %s\n", name)
	fmt.Printf("\n%s\n", cli.Bold("What the project uses"))
	for _, row := range usageRows(r.Usage) {
		cli.Printf("  "+cli.Bold("%-11s")+" %s\n", row[0], row[1])
	}
	renderQuestions(r, all)
	renderAnswered(r)
	if len(r.Settings) > 0 {
		fmt.Printf("\n%s\n", cli.Bold("Turned down in gofastr.settings.yml"))
		for _, line := range r.Settings {
			cli.Printf("  %s\n", line)
		}
	}
	if len(r.Errors) > 0 {
		fmt.Printf("\n%s\n", cli.Bold("Could not be read, so this report is incomplete"))
		for _, line := range r.Errors {
			cli.Printf("  "+cli.Red("%s")+"\n", line)
		}
	}
	fmt.Println()
	switch {
	case r.Open > 0:
		cli.Info("%s, %s. Change the code, or answer on the line: //gofastr:allow(<rule>) <why>",
			plural(len(r.Questions), "open question"), plural(r.Open, "place"))
		cli.Info("The long answer for a rule: gofastr verify --explain %s", r.Questions[0].Rule)
	case len(r.Errors) == 0:
		cli.Success("No open questions.")
	}
	if r.Other > 0 {
		cli.Info("%s doctor does not ask about: gofastr verify", plural(r.Other, "other finding"))
	}
}

func renderQuestions(r *report, all bool) {
	last := ""
	for _, q := range r.Questions {
		if q.Topic != last {
			last = q.Topic
			cli.Printf("\n"+cli.Bold("%s")+"\n", topicTitle(q.Topic))
		}
		cli.Printf("  "+cli.Yellow("?")+" "+cli.Bold("%s")+" "+cli.Dim("%s, %s")+"\n", q.Ask, q.Rule, plural(len(q.Places), "place"))
		for i, p := range q.Places {
			if !all && i == placesShown {
				cli.Printf("      "+cli.Dim("and %d more: gofastr doctor --topic %s --all")+"\n", len(q.Places)-i, q.Topic)
				break
			}
			mark := ""
			if p.Severity == contracts.SeverityError {
				mark = cli.Red("error") + " "
			}
			cli.Printf("      "+mark+"%s:%d  %s\n", p.File, p.Line, p.Message)
		}
		cli.Printf("      "+cli.Dim("Instead: %s")+"\n", q.Instead)
	}
}

func renderAnswered(r *report) {
	if len(r.Answered) == 0 {
		return
	}
	fmt.Printf("\n%s\n", cli.Bold("Answered in the code"))
	type key struct{ rule, reason string }
	places := map[key][]string{}
	for _, a := range r.Answered {
		k := key{a.Rule, a.Reason}
		places[k] = append(places[k], fmt.Sprintf("%s:%d", a.File, a.Line))
	}
	for _, a := range r.Answered {
		k := key{a.Rule, a.Reason}
		at := places[k]
		if at == nil {
			continue
		}
		delete(places, k)
		where := at[0]
		if len(at) > 1 {
			where = fmt.Sprintf("%s and %d more", at[0], len(at)-1)
		}
		cli.Printf("  "+cli.Green("✓")+" %s "+cli.Dim("%s, %s")+"\n", a.Ask, a.Rule, where)
		cli.Printf("      %s\n", a.Reason)
	}
}

func topicTitle(id string) string {
	for _, t := range topics {
		if t.id == id {
			return t.title
		}
	}
	return id
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func usageRows(u analyzers.Usage) [][2]string {
	list := func(parts ...string) string {
		var kept []string
		for _, p := range parts {
			if p != "" {
				kept = append(kept, p)
			}
		}
		return strings.Join(kept, " · ")
	}
	some := func(n int, format string) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf(format, n)
	}
	nouns := func(n int, noun string) string {
		if n == 0 {
			return ""
		}
		return plural(n, noun)
	}
	auth := "not wired"
	switch {
	case u.Auth.Configured && u.Auth.Mounted:
		auth = "battery/auth, mounted"
	case u.Auth.Configured:
		auth = "battery/auth, configured but not mounted"
	case u.Auth.Mounted:
		auth = "battery/auth middleware mounted"
	}
	batteries := "none"
	if len(u.Batteries) > 0 {
		batteries = strings.Join(u.Batteries, ", ")
	}
	return [][2]string{
		{"Entities", list(fmt.Sprintf("%d declared", u.Entities.Declared), some(u.Entities.CRUD, "%d serve CRUD"),
			some(u.Entities.CRUDOff, "%d with CRUD off"),
			some(u.Entities.CRUDUnread, "%d set CRUD in a way doctor cannot read"), some(u.Entities.MCP, "%d on MCP"), some(u.Entities.OwnerScoped, "%d scoped by owner"),
			some(u.Entities.TenantScoped, "%d by tenant"), some(u.Entities.Public, "%d public"))},
		{"Routes", list(plural(u.Routes.Screens, "screen"), fmt.Sprintf("%d hand-written", u.Routes.Handler),
			some(u.Routes.Writes, "%d of them write"), some(u.Routes.Writes-u.Routes.GuardedWrites, "%d of those outside a guarded group"))},
		{"Sign-in", auth},
		{"Batteries", batteries},
		{"Components", list(fmt.Sprintf("%s to %s", plural(u.UI.Kit, "call"), plural(u.UI.Components, "kit component")),
			some(u.UI.Headless, "%d headless"), nouns(u.UI.Elements, "plain element"))},
		{"Styles", list(plural(u.Styles.Owned, "owned sheet"), nouns(u.Styles.Tokens, "token sheet"), some(u.Styles.Other, "%d other"))},
		{"JavaScript", list(plural(u.Scripts.Registered, "registered behaviour"),
			nouns(u.Scripts.Other, "other file")+some(u.Scripts.OtherLines, " (%d lines)"))},
	}
}

func printUsage() {
	cli.Printf("\n"+cli.Bold("gofastr doctor")+`: what this project takes from the framework, and why not the rest

`+cli.Bold("Usage")+`:
  gofastr doctor [dir] [flags]

Reads the source and reports:
  - what the project uses: entities, routes, sign-in, batteries, components,
    styles and JavaScript
  - a question for each place it writes by hand what the framework has, or
    turns a protection off
  - the answers already in the code, from //gofastr:allow(RULE) <why>

It runs the rules of gofastr verify and does not run go vet. gofastr verify
is the check that fails a build; doctor is the report you read.

`+cli.Bold("Flags")+`:
  --topic <name>   Ask about one topic, or several with commas:
                   %s
  --all            Print every place, not the first %d of each question
  --json           Machine-readable report
  --strict         Exit 1 while a question is open
  --help           This message

`+cli.Bold("Exit codes")+`: 0 report printed · 1 part of the project could not be read, or --strict
with a question open · 2 bad usage or an unreadable settings file
`, strings.Join(topicIDs(), ", "), placesShown)
}
