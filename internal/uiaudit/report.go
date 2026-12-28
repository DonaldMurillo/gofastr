package uiaudit

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// FormatReport renders a concise, 4-axis (WHERE / WHAT / EVIDENCE / HOW) terminal report.
func FormatReport(g *AuditGraph) string {
	var b strings.Builder
	active := g.ActiveFindings()

	appendReportHeader(&b, g, len(active))
	appendUnreachableSection(&b, g.Unreachable)
	notChecked := g.AllNotChecked()
	appendNotCheckedSection(&b, notChecked)

	if len(g.Nodes) == 0 {
		b.WriteString("\nNo page was checked, so this run fails.\n")
		return b.String()
	}
	blocked := slices.ContainsFunc(notChecked, func(n NotChecked) bool { return n.Blocking })
	if len(active) == 0 && len(g.Unreachable) == 0 && g.Escalations == 0 && !blocked {
		b.WriteString("\nAll checked pages passed layout, interaction-shift, sidebar, and visual-hierarchy checks.\n")
		appendTasteSummary(&b, g)
		return b.String()
	}

	if len(active) > 0 {
		appendFindingsSection(&b, active)
	}
	appendTasteSummary(&b, g)
	if g.Escalations > 0 {
		appendEscalationsSection(&b, g.Nodes)
	}
	return b.String()
}

func appendReportHeader(b *strings.Builder, g *AuditGraph, activeCount int) {
	fmt.Fprintf(b, "GoFastr UI Audit (%s, discovery=%s, %dms)\n", g.BaseURL, g.Discovery, g.DurationMs)
	fmt.Fprintf(b, "Pages: %d | Checks: %d | Findings: %d", len(g.Pages), len(g.Nodes), activeCount)
	if g.WaivedCount > 0 {
		fmt.Fprintf(b, " (%d waived)", g.WaivedCount)
	}
	if g.Escalations > 0 {
		fmt.Fprintf(b, " | Escalated: %d", g.Escalations)
	}
	if len(g.Unreachable) > 0 {
		fmt.Fprintf(b, " | Unreachable: %d", len(g.Unreachable))
	}
	if n := len(g.AllNotChecked()); n > 0 {
		fmt.Fprintf(b, " | Not checked: %d", n)
	}
	b.WriteString("\n")
}

func appendUnreachableSection(b *strings.Builder, unreachable []Unreachable) {
	if len(unreachable) == 0 {
		return
	}
	b.WriteString("\nUnreachable pages:\n")
	for _, u := range unreachable {
		fmt.Fprintf(b, "  - %s: %s\n", u.Route, u.Reason)
	}
}

// appendNotCheckedSection prints one line per check and reason, since a rule
// with no LLM behind it fails the same way on every page.
func appendNotCheckedSection(b *strings.Builder, items []NotChecked) {
	if len(items) == 0 {
		return
	}
	type group struct {
		check, reason string
		blocking      bool
	}
	where := map[group][]string{}
	var order []group
	for _, it := range items {
		k := group{it.Check, it.Reason, it.Blocking}
		if _, ok := where[k]; !ok {
			order = append(order, k)
			where[k] = nil
		}
		if at := it.location(); at != "" {
			where[k] = append(where[k], at)
		}
	}
	b.WriteString("\nNot checked:\n")
	for _, k := range order {
		tag := ""
		if k.blocking {
			tag = "[BLOCKING] "
		}
		fmt.Fprintf(b, "  - %s%s: %s\n", tag, k.check, k.reason)
		switch at := where[k]; len(at) {
		case 0:
		case 1:
			fmt.Fprintf(b, "      on %s\n", at[0])
		default:
			fmt.Fprintf(b, "      on %s and %d more\n", at[0], len(at)-1)
		}
	}
}

func (n NotChecked) location() string {
	if n.Viewport == "" {
		return n.Route
	}
	return fmt.Sprintf("%s (%s, %s)", n.Route, n.Viewport, n.Scheme)
}

func appendFindingsSection(b *strings.Builder, active []AuditFinding) {
	sorted := append([]AuditFinding(nil), active...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return findingLess(sorted[i], sorted[j])
	})
	b.WriteString("\nFindings:\n")
	for _, f := range sorted {
		appendFindingEntry(b, f)
	}
}

func findingLess(a, b AuditFinding) bool {
	if a.Advisory != b.Advisory {
		return !a.Advisory
	}
	if severityRank(a.Severity) != severityRank(b.Severity) {
		return severityRank(a.Severity) < severityRank(b.Severity)
	}
	if a.Route != b.Route {
		return a.Route < b.Route
	}
	if a.Viewport != b.Viewport {
		return a.Viewport < b.Viewport
	}
	return a.RuleID < b.RuleID
}

func appendFindingEntry(b *strings.Builder, f AuditFinding) {
	tag := strings.ToUpper(string(f.Severity))
	if f.Advisory {
		tag += "|ADVISORY"
	}
	fmt.Fprintf(b, "\n[%s] %s\n", tag, f.RuleID)
	where := fmt.Sprintf("%s (%s, %s)", f.Route, f.Viewport, f.Scheme)
	if f.Selector != "" {
		where += " -> " + f.Selector
	}
	if f.SourceFile != "" {
		where += " [" + f.SourceFile + "]"
	}
	fmt.Fprintf(b, "  WHERE:    %s\n", where)
	fmt.Fprintf(b, "  WHAT:     %s\n", f.Summary)
	fmt.Fprintf(b, "  EVIDENCE: %s (tier=%s, conf=%.2f)\n", f.Evidence, f.Stage, f.Confidence)
	fmt.Fprintf(b, "  HOW:      %s\n", f.FixHint)
	if f.ScreenshotPath != "" {
		fmt.Fprintf(b, "  SHOT:     %s\n", f.ScreenshotPath)
	}
}

func appendEscalationsSection(b *strings.Builder, nodes []AuditNode) {
	b.WriteString("\nNeeds visual review (ESCALATE — re-run with --llm-url/--llm-model or inspect screenshots):\n")
	for _, n := range nodes {
		if n.Status != AuditEscalate {
			continue
		}
		reason := "borderline hierarchy"
		if len(n.Traces) > 0 {
			reason = n.Traces[len(n.Traces)-1].Reason
		}
		fmt.Fprintf(b, "  - %s (%s, %s): %s\n", n.Route, n.Viewport, n.Scheme, reason)
	}
}

type tasteSummaryData struct {
	sum         float64
	count       int
	profileName string
	escalated   []string
	notes       []string
}

func collectTasteSummary(nodes []AuditNode) tasteSummaryData {
	var data tasteSummaryData
	for _, n := range nodes {
		accumulateNodeTaste(&data, n)
		for _, cn := range n.CritiqueNotes {
			data.notes = append(data.notes, formatCritiqueNote(n, cn))
		}
	}
	return data
}

func accumulateNodeTaste(data *tasteSummaryData, n AuditNode) {
	if n.Taste == nil {
		return
	}
	data.sum += n.Taste.Score
	data.count++
	if data.profileName == "" {
		data.profileName = n.Taste.Profile
	}
	if n.Taste.Escalate {
		data.escalated = append(data.escalated, fmt.Sprintf("%s (%s, %s): %s", n.Route, n.Viewport, n.Scheme, n.Taste.EscalateWhy))
	}
}

func formatCritiqueNote(n AuditNode, cn CritiqueNote) string {
	line := fmt.Sprintf("  - %s (%s, %s) [%s|%s]: %s", n.Route, n.Viewport, n.Scheme, cn.Category, cn.Stage, cn.Summary)
	if cn.FixHint != "" {
		line += " -> " + cn.FixHint
	}
	return line
}

func appendTasteSummary(b *strings.Builder, g *AuditGraph) {
	data := collectTasteSummary(g.Nodes)
	if data.count > 0 {
		fmt.Fprintf(b, "\nTaste Summary (advisory, profile=%s): avg=%.1f/100 across %d view(s)\n",
			data.profileName, data.sum/float64(data.count), data.count)
		appendTasteEscalations(b, data.escalated)
	}
	if len(data.notes) > 0 {
		b.WriteString("\nQualitative Vision Critique Notes (unverified, non-blocking):\n")
		for _, ln := range data.notes {
			b.WriteString(ln + "\n")
		}
	}
}

func appendTasteEscalations(b *strings.Builder, escalated []string) {
	if len(escalated) == 0 {
		return
	}
	b.WriteString("  Taste uncertainty (re-run with --llm-url/--llm-model for composite contact-sheet critique):\n")
	for _, e := range escalated {
		fmt.Fprintf(b, "    - %s\n", e)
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
