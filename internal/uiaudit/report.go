package uiaudit

import (
	"fmt"
	"sort"
	"strings"
)

// FormatReport renders a concise, 4-axis (WHERE / WHAT / EVIDENCE / HOW) terminal report.
func FormatReport(g *AuditGraph) string {
	var b strings.Builder
	active := g.ActiveFindings()

	fmt.Fprintf(&b, "GoFastr UI Audit (%s, discovery=%s, %dms)\n", g.BaseURL, g.Discovery, g.DurationMs)
	fmt.Fprintf(&b, "Pages: %d | Checks: %d | Findings: %d", len(g.Pages), len(g.Nodes), len(active))
	if g.WaivedCount > 0 {
		fmt.Fprintf(&b, " (%d waived)", g.WaivedCount)
	}
	if g.Escalations > 0 {
		fmt.Fprintf(&b, " | Escalated: %d", g.Escalations)
	}
	if len(g.Unreachable) > 0 {
		fmt.Fprintf(&b, " | Unreachable: %d", len(g.Unreachable))
	}
	b.WriteString("\n")

	if len(g.Unreachable) > 0 {
		b.WriteString("\nUnreachable pages:\n")
		for _, u := range g.Unreachable {
			fmt.Fprintf(&b, "  - %s: %s\n", u.Route, u.Reason)
		}
	}

	if len(active) == 0 && len(g.Unreachable) == 0 && g.Escalations == 0 {
		b.WriteString("\nAll checked pages passed layout, interaction-shift, sidebar, and visual-hierarchy checks.\n")
		appendTasteSummary(&b, g)
		return b.String()
	}

	if len(active) > 0 {
		sorted := append([]AuditFinding(nil), active...)
		sort.SliceStable(sorted, func(i, j int) bool {
			if sorted[i].Advisory != sorted[j].Advisory {
				return !sorted[i].Advisory // blocking defects first, advisory taste notes after
			}
			if severityRank(sorted[i].Severity) != severityRank(sorted[j].Severity) {
				return severityRank(sorted[i].Severity) < severityRank(sorted[j].Severity)
			}
			if sorted[i].Route != sorted[j].Route {
				return sorted[i].Route < sorted[j].Route
			}
			if sorted[i].Viewport != sorted[j].Viewport {
				return sorted[i].Viewport < sorted[j].Viewport
			}
			return sorted[i].RuleID < sorted[j].RuleID
		})
		b.WriteString("\nFindings:\n")
		for _, f := range sorted {
			tag := strings.ToUpper(string(f.Severity))
			if f.Advisory {
				tag += "|ADVISORY"
			}
			fmt.Fprintf(&b, "\n[%s] %s\n", tag, f.RuleID)
			where := fmt.Sprintf("%s (%s, %s)", f.Route, f.Viewport, f.Scheme)
			if f.Selector != "" {
				where += " -> " + f.Selector
			}
			if f.SourceFile != "" {
				where += " [" + f.SourceFile + "]"
			}
			fmt.Fprintf(&b, "  WHERE:    %s\n", where)
			fmt.Fprintf(&b, "  WHAT:     %s\n", f.Summary)
			fmt.Fprintf(&b, "  EVIDENCE: %s (tier=%s, conf=%.2f)\n", f.Evidence, f.Stage, f.Confidence)
			fmt.Fprintf(&b, "  HOW:      %s\n", f.FixHint)
			if f.ScreenshotPath != "" {
				fmt.Fprintf(&b, "  SHOT:     %s\n", f.ScreenshotPath)
			}
		}
	}

	appendTasteSummary(&b, g)

	if g.Escalations > 0 {
		b.WriteString("\nNeeds visual review (ESCALATE — re-run with --llm-url/--llm-model or inspect screenshots):\n")
		for _, n := range g.Nodes {
			if n.Status == AuditEscalate {
				reason := "borderline hierarchy"
				if len(n.Traces) > 0 {
					reason = n.Traces[len(n.Traces)-1].Reason
				}
				fmt.Fprintf(&b, "  - %s (%s, %s): %s\n", n.Route, n.Viewport, n.Scheme, reason)
			}
		}
	}

	return b.String()
}

func appendTasteSummary(b *strings.Builder, g *AuditGraph) {
	var sum float64
	var count int
	profileName := ""
	var notes []string
	var escalated []string
	for _, n := range g.Nodes {
		if n.Taste != nil {
			sum += n.Taste.Score
			count++
			if profileName == "" {
				profileName = n.Taste.Profile
			}
			if n.Taste.Escalate {
				escalated = append(escalated, fmt.Sprintf("%s (%s, %s): %s", n.Route, n.Viewport, n.Scheme, n.Taste.EscalateWhy))
			}
		}
		for _, cn := range n.CritiqueNotes {
			line := fmt.Sprintf("  - %s (%s, %s) [%s|%s]: %s", n.Route, n.Viewport, n.Scheme, cn.Category, cn.Stage, cn.Summary)
			if cn.FixHint != "" {
				line += " -> " + cn.FixHint
			}
			notes = append(notes, line)
		}
	}
	if count > 0 {
		fmt.Fprintf(b, "\nTaste Summary (advisory, profile=%s): avg=%.1f/100 across %d view(s)\n", profileName, sum/float64(count), count)
		if len(escalated) > 0 {
			b.WriteString("  Taste uncertainty (re-run with --llm-url/--llm-model for composite contact-sheet critique):\n")
			for _, e := range escalated {
				fmt.Fprintf(b, "    - %s\n", e)
			}
		}
	}
	if len(notes) > 0 {
		b.WriteString("\nQualitative Vision Critique Notes (unverified, non-blocking):\n")
		for _, ln := range notes {
			b.WriteString(ln + "\n")
		}
	}
}

func severityRank(s Severity) int {
	switch s {
	case SeverityHigh:
		return 0
	case SeverityMedium:
		return 1
	case SeverityLow:
		return 2
	default:
		return 3
	}
}
