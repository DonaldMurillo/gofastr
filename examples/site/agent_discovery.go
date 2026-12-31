package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/seo"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	repoURL       = "https://github.com/DonaldMurillo/gofastr"
	hostSkillFile = ".claude/skills/gofastr-host/SKILL.md"
	hostSkillPath = "/.well-known/agent-skills/gofastr-host/SKILL.md"
)

func llmsWhenToUse() string {
	return `Use GoFastr when you want to:

- build a web app in Go with server-rendered pages and no separate frontend build
- get database tables, a REST API and OpenAPI docs from one entity declaration
- ship one binary that runs on SQLite or Postgres
- give agents MCP tools that go through the same handlers and access checks as the HTTP API

Pick something else when most of the app runs in the browser, or when it needs components built for React or another JavaScript framework.

To start, read [Get started](/docs/get-started.md). To look something up, call ` + "`framework_docs_search`" + ` on the MCP server at ` + publicURL() + "/mcp" + ` (streamable HTTP). It needs no login.`
}

func llmsCLI() *uihost.CLIToolConfig {
	return &uihost.CLIToolConfig{Name: "gofastr", Install: installCommand(), Docs: "/docs/cli.md"}
}

// skillField reads one single-line field of a SKILL.md's frontmatter.
func skillField(skill, name string) string {
	_, rest, _ := strings.Cut(skill, "\n"+name+": ")
	value, _, _ := strings.Cut(rest, "\n")
	return strings.Trim(value, `"`)
}

func agentSkills() []framework.AgentSkillEntry {
	skill := mustProjectDoc(hostSkillFile)
	return []framework.AgentSkillEntry{{
		Name:        skillField(skill, "name"),
		Description: skillField(skill, "description"),
		URL:         publicURL() + hostSkillPath,
		Digest:      fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(skill))),
	}}
}

func mountAgentSkill(r *router.Router) {
	skill := []byte(mustProjectDoc(hostSkillFile))
	r.Get(hostSkillPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(skill)
	}))
}

func (*HomeScreen) ScreenSchema(context.Context) []seo.Thing {
	software := seo.NewSoftwareApplication()
	software.Name = "GoFastr"
	software.Description = homeDescription
	software.URL = publicURL()
	software.Image = publicURL() + shareImagePath
	software.ApplicationCategory = "DeveloperApplication"
	software.OperatingSystem = "macOS, Linux, Windows"
	software.ProgrammingLanguage = "Go"
	software.CodeRepository = repoURL
	software.License = publicURL() + "/license"
	if siteVersion != "dev" {
		software.SoftwareVersion = siteVersion
	}
	offer := seo.NewOffer()
	offer.Price, offer.PriceCurrency = "0", "USD"
	software.Offers = &offer

	website := seo.NewWebSite()
	website.Name, website.URL = "GoFastr", publicURL()
	search := seo.NewSearchAction(publicURL() + "/search?q={search_term_string}")
	website.PotentialAction = &search
	return []seo.Thing{software, website}
}
