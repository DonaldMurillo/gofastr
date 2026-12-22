package verifycmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const placesShown = 5

func printReport(r *choiceReport, found *contracts.Report, all bool) {
	name := r.Project
	if r.Framework != "" {
		name += " on gofastr " + r.Framework
	}
	cli.Printf("\n"+cli.Bold("GoFastr report")+": %s\n", name)
	fmt.Printf("\n%s\n", cli.Bold("What the project uses"))
	for _, row := range usageRows(r.Usage) {
		cli.Printf("  "+cli.Bold("%-11s")+" %s\n", row[0], row[1])
	}
	printQuestions(r, all)
	printAnswered(r)
	printLines("Turned down in "+settings.FileName, found.Relaxations)
	printLines("Could not be read, so this report is incomplete", slices.Concat(found.Errors, r.Unread))
	fmt.Println()
	switch {
	case r.Open > 0:
		cli.Info("%s, %s. Change the code, or answer on the line: //gofastr:allow(<rule>) <why>",
			plural(len(r.Questions), "open question"), plural(r.Open, "place"))
		cli.Info("The long answer for a rule: gofastr verify --explain %s", r.Questions[0].Rule)
	case len(found.Errors)+len(r.Unread) == 0:
		cli.Success("No open questions.")
	}
	printLeftOut(r, found)
}

// printLeftOut says how many findings the report does not show, and why.
func printLeftOut(r *choiceReport, found *contracts.Report) {
	if r.Other > 0 {
		cli.Info("%s with no question here: run gofastr verify without --report", plural(r.Other, "other finding"))
	}
	if found.Baselined > 0 {
		cli.Info("%s not shown: the baseline accepts them", plural(found.Baselined, "finding"))
	}
	if found.OutsideChange > 0 {
		cli.Info("%s not shown: outside the change", plural(found.OutsideChange, "finding"))
	}
}

func printLines(title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	cli.Printf("\n"+cli.Bold("%s")+"\n", title)
	for _, line := range lines {
		cli.Printf("  %s\n", line)
	}
}

func printQuestions(r *choiceReport, all bool) {
	last := ""
	for _, q := range r.Questions {
		if q.Topic != last {
			last = q.Topic
			cli.Printf("\n"+cli.Bold("%s")+"\n", topicTitle(q.Topic))
		}
		cli.Printf("  "+cli.Yellow("?")+" "+cli.Bold("%s")+" "+cli.Dim("%s, %s")+"\n", q.Ask, q.Rule, plural(len(q.Places), "place"))
		for i, p := range q.Places {
			if !all && i == placesShown {
				cli.Printf("      "+cli.Dim("and %d more: add --verbose")+"\n", len(q.Places)-i)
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

func printAnswered(r *choiceReport) {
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
			some(u.Entities.CRUDUnread, "%d set CRUD in a way verify cannot read"), some(u.Entities.MCP, "%d on MCP"), some(u.Entities.OwnerScoped, "%d scoped by owner"),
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
