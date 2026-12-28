package auditcmd

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/seoaudit"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func runAuditSEO(args []string) {
	if cli.HasHelpFlag(args) {
		fmt.Println(`Usage: gofastr audit seo --url <origin> [--pages /path,/other] [--root <dir>] [--json]

Audit public HTML pages in signed-out Chrome. Check titles, descriptions,
canonical links, sitemap membership, robots.txt and indexing conflicts.
Core Web Vitals lab limits are LCP 2500 ms, CLS 0.1 and Tab interaction 200 ms.
--pages adds concrete paths to automatic discovery. GOFASTR_SEO_URL supplies
the origin for audit, verify and build. See gofastr docs seo.`)
		return
	}
	fs := flag.NewFlagSet("seo", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	base := fs.String("url", os.Getenv("GOFASTR_SEO_URL"), "HTTP(S) origin")
	root := fs.String("root", ".", "project directory")
	pages := fs.String("pages", "", "additional pages")
	machine := fs.Bool("json", false, "JSON output")
	fail := func(err error) {
		if *machine {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"passed": false, "error": err.Error()})
		} else {
			cli.Fail("audit seo: %v", err)
		}
		cli.OsExit(2)
	}
	if err := fs.Parse(args); err != nil {
		fail(err)
		return
	}
	if fs.NArg() != 0 || *base == "" || *root == "" {
		fail(fmt.Errorf("provide --url <origin> and a project root. See gofastr audit seo --help"))
		return
	}
	var extra []string
	if *pages != "" {
		extra = strings.Split(*pages, ",")
	}
	cfg, err := contracts.LoadConfig(*root, "")
	if err != nil {
		fail(err)
		return
	}
	pass, err := contracts.NewPass(*root, cfg)
	if err != nil {
		fail(err)
		return
	}
	result, err := seoaudit.Audit(pass, *base, extra)
	if err != nil {
		fail(err)
		return
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Capabilities: []contracts.Capability{contracts.CapSEO}})
	if err != nil {
		fail(err)
		return
	}
	if err := printSEO(*machine, result, report); err != nil {
		fail(err)
		return
	}
	if !report.Passed() {
		cli.OsExit(1)
	}
}

func sample(value *float64, unit string) string {
	if value == nil {
		return "unavailable"
	}
	return fmt.Sprintf("%.5g%s", *value, unit)
}

func printSEO(machine bool, result *contracts.SEOAudit, report *contracts.Report) error {
	if machine {
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{
			"passed": report.Passed(), "pages": result.Pages, "unexpanded": result.Unexpanded,
			"diagnostics": report.Diagnostics, "deferred": report.Deferred, "pending": report.PendingDeferrals(), "errors": report.Errors,
		}); err != nil {
			return err
		}
	} else {
		cli.Info("SEO audit checked %d public URL(s).", len(result.Pages))
		for _, page := range result.Pages {
			if v := page.Vitals; v != nil {
				cli.Printf("    %s  lab LCP %s  CLS %s  INP %s\n", page.Path,
					sample(v.LCPMillis, " ms"), sample(v.CLS, ""), sample(v.INPMillis, " ms"))
			}
		}
		if result.Unexpanded > 0 {
			cli.Warn("%d dynamic route(s) have no StaticPaths. Supply concrete URLs with --pages.", result.Unexpanded)
		}
		fmt.Print(contracts.FormatText(report, contracts.TextOptions{Color: cli.StdoutIsTTY}))
	}
	return nil
}
