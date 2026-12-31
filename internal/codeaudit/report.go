package codeaudit

import (
	"fmt"
	"strings"
)

// FormatReport renders a concise 4-axis (WHERE / WHAT / EVIDENCE / HOW) report
// clearly separating blocking `gofastr verify` errors from optional `gofastr audit code`
// best-practice and recipe nudges.
func FormatReport(g *CodeGraph) string {
	var b strings.Builder
	fmt.Fprintf(&b, "GoFastr Code & Recipe Audit (%s, %dms)\n", g.Root, g.DurationMs)
	fmt.Fprintf(&b, "Verify errors: %d | Audit best-practices: %d | Escalated: %d | Scores: hygiene=%.0f/100 recipe=%.0f/100\n",
		len(g.VerifyFindings), len(g.AuditFindings), len(g.Escalations), g.HygieneScore, g.RecipeScore)
	fmt.Fprintf(&b, "Surface: %d entity(s) (%d tenant-scoped, %d owner-scoped) | %d screen(s), %d handler(s) | UI kit=%d, html=%d | auth(configured=%t, mounted=%t)\n",
		g.Usage.Entities.Declared, g.Usage.Entities.TenantScoped, g.Usage.Entities.OwnerScoped,
		g.Usage.Routes.Screens, g.Usage.Routes.Handler,
		g.Usage.UI.Kit, g.Usage.UI.Elements,
		g.Usage.Auth.Configured, g.Usage.Auth.Mounted)

	writeErrors(&b, g.Errors)
	if len(g.VerifyFindings) == 0 && len(g.AuditFindings) == 0 && len(g.Escalations) == 0 {
		if len(g.Errors) == 0 {
			b.WriteString("\nClean: zero verify errors and zero recipe/hygiene nudges.\n")
		}
		return b.String()
	}

	writeFindings(&b, "\nBlocking Contract Errors (`gofastr verify` lane):\n", g.VerifyFindings)
	writeFindings(&b, "\nOptional Best Practices & Recipe Nudges (`gofastr audit code` advisory lane):\n", g.AuditFindings)
	if len(g.Escalations) > 0 {
		b.WriteString("\nNeeds Architectural Review (ESCALATE — re-run with --llm-url/--llm-model or annotate explicitly):\n")
		for _, e := range g.Escalations {
			fmt.Fprintf(&b, "  - %s:%d (%s): %s\n", e.File, e.Line, e.Target, e.Reason)
		}
	}
	for _, tr := range g.Traces {
		if tr.Stage == StageBYOLLM && tr.Decision == "ERROR" {
			fmt.Fprintf(&b, "\nLLM review failed, so the items above are not settled: %s\n", tr.Reason)
		}
	}

	b.WriteString("\nTip: Move any rule between `gofastr audit code` (advisory) and `gofastr verify` (error) in gofastr.settings.yml:\n")
	b.WriteString("  contracts:\n    rules:\n      GOFASTR2007: error      # promote recipe nudge into blocking verify error\n      GOFASTR1906: advisory   # demote verify rule into optional audit nudge\n")
	return b.String()
}

func writeFinding(b *strings.Builder, f CodeFinding) {
	tag := strings.ToUpper(f.Severity)
	if f.Advisory {
		tag += "|ADVISORY"
	}
	fmt.Fprintf(b, "\n[%s] %s", tag, f.RuleID)
	if f.RecipeID != "" {
		fmt.Fprintf(b, " (recipe=%s)", f.RecipeID)
	}
	b.WriteString("\n")
	where := f.File
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	fmt.Fprintf(b, "  WHERE:    %s\n", where)
	fmt.Fprintf(b, "  WHAT:     %s\n", f.Summary)
	if f.Evidence != "" {
		fmt.Fprintf(b, "  EVIDENCE: %s (tier=%s, conf=%.2f)\n", f.Evidence, f.Stage, f.Confidence)
	} else {
		fmt.Fprintf(b, "  EVIDENCE: tier=%s, conf=%.2f\n", f.Stage, f.Confidence)
	}
	fmt.Fprintf(b, "  HOW:      %s\n", f.FixHint)
	if f.LaneHint != "" {
		fmt.Fprintf(b, "  LANE:     %s\n", f.LaneHint)
	}
}

func writeErrors(b *strings.Builder, errs []string) {
	if len(errs) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%d analyzer(s) did not run, so this audit is incomplete:\n", len(errs))
	for _, msg := range errs {
		fmt.Fprintf(b, "  - %s\n", msg)
	}
}

func writeFindings(b *strings.Builder, heading string, list []CodeFinding) {
	if len(list) == 0 {
		return
	}
	b.WriteString(heading)
	for _, f := range list {
		writeFinding(b, f)
	}
}
