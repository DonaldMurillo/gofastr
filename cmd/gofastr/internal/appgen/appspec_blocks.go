package appgen

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
)

var (
	appSpecGapMap = map[string]string{
		"none": "ui.GapNone", "xs": "ui.GapXS", "sm": "ui.GapSM",
		"lg": "ui.GapLG", "xl": "ui.GapXL", "2xl": "ui.Gap2XL",
	}
	appSpecAlignMap = map[string]string{
		"center": "ui.AlignCenter", "end": "ui.AlignEnd", "baseline": "ui.AlignBaseline", "stretch": "ui.AlignStretch",
	}
	appSpecJustifyMap = map[string]string{
		"center": "ui.JustifyCenter", "end": "ui.JustifyEnd", "between": "ui.JustifyBetween", "around": "ui.JustifyAround",
	}
)

func lookupOr(m map[string]string, value, fallback string) string {
	if v, ok := m[strings.ToLower(strings.TrimSpace(value))]; ok {
		return v
	}
	return fallback
}

func appSpecGapExpr(value string) string   { return lookupOr(appSpecGapMap, value, "ui.GapMD") }
func appSpecAlignExpr(value string) string { return lookupOr(appSpecAlignMap, value, "ui.AlignStart") }
func appSpecJustifyExpr(value string) string {
	return lookupOr(appSpecJustifyMap, value, "ui.JustifyStart")
}

func appSpecAxisFields(block appspec.AppSpecBlock) string {
	out := ""
	if v := appspec.AppSpecProp(block, "align"); strings.TrimSpace(v) != "" {
		out += ", Align: " + appSpecAlignExpr(v)
	}
	if v := appspec.AppSpecProp(block, "justify"); strings.TrimSpace(v) != "" {
		out += ", Justify: " + appSpecJustifyExpr(v)
	}
	return out
}

func appSpecCardHeadingLevel(screen appspec.AppSpecScreen, path []int) string {
	blocks := screen.Body
	for depth, i := range path {
		if depth == len(path)-1 || i < 0 || i >= len(blocks) {
			break
		}
		ancestor := blocks[i]
		switch strings.ToLower(strings.TrimSpace(ancestor.Kind)) {
		case "section", "card":
			if appspec.AppSpecProp(ancestor, "heading") != "" {
				return ""
			}
		}
		blocks = ancestor.Children
	}
	return ", HeadingLevel: 2"
}

func appSpecSectionChildrenAreCards(children []appspec.AppSpecBlock) bool {
	if len(children) == 0 {
		return false
	}
	for _, c := range children {
		switch strings.ToLower(strings.TrimSpace(c.Kind)) {
		case "card", "stat_card":
		default:
			return false
		}
	}
	return true
}

func renderAppSpecCatalogBlock(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) (string, bool) {
	kind := strings.ToLower(strings.TrimSpace(block.Kind))
	tx := func(s string) string { return appSpecTx(bp, s) }
	childExprs := func() string {
		parts := make([]string, 0, len(block.Children))
		for i, ch := range block.Children {
			cp := append(append([]int(nil), path...), i)
			parts = append(parts, renderAppSpecBlockForScreen(bp, screen, ch, cp, entityMap, apiBase))
		}
		return strings.Join(parts, ", ")
	}
	if appspec.AppSpecControlKind(kind) {
		var children []string
		for i, ch := range block.Children {
			cp := append(append([]int(nil), path...), i)
			children = append(children, renderAppSpecBlockForScreen(bp, screen, ch, cp, entityMap, apiBase))
		}
		return renderAppSpecControlBlock(bp, block, children)
	}
	switch kind {
	case "stack":
		cfg := fmt.Sprintf("ui.StackConfig{Gap: %s%s}", appSpecGapExpr(appspec.AppSpecProp(block, "gap")), appSpecAxisFields(block))
		children := childExprs()
		if children == "" {
			return "ui.Stack(" + cfg + ")", true
		}
		return "ui.Stack(" + cfg + ", " + children + ")", true
	case "cluster":
		cfg := fmt.Sprintf("ui.ClusterConfig{Gap: %s%s, NoWrap: %t}", appSpecGapExpr(appspec.AppSpecProp(block, "gap")), appSpecAxisFields(block), appspec.AppSpecBoolProp(block, "no_wrap"))
		children := childExprs()
		if children == "" {
			return "ui.Cluster(" + cfg + ")", true
		}
		return "ui.Cluster(" + cfg + ", " + children + ")", true
	case "grid", "stat_grid":
		min := appspec.AppSpecProp(block, "min")
		if min == "" {
			if kind == "stat_grid" {
				min = "12rem"
			} else {
				min = "16rem"
			}
		}
		cfg := fmt.Sprintf("ui.GridConfig{Min: %q, Gap: %s}", min, appSpecGapExpr(appspec.AppSpecProp(block, "gap")))
		children := childExprs()
		if children == "" {
			return "ui.Grid(" + cfg + ")", true
		}
		return "ui.Grid(" + cfg + ", " + children + ")", true
	case "page_header":
		cfg := fmt.Sprintf("ui.PageHeaderConfig{Title: %s, Subtitle: %s, Eyebrow: %s}", tx(appspec.AppSpecProp(block, "title")), tx(appspec.AppSpecProp(block, "subtitle")), tx(appspec.AppSpecProp(block, "eyebrow")))
		return "ui.PageHeader(" + cfg + ")", true
	case "hero":
		title := appspec.AppSpecProp(block, "title")
		var ctas []string
		if t := appspec.AppSpecProp(block, "cta_text"); t != "" {
			ctas = append(ctas, fmt.Sprintf("ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonPrimary})", tx(t), appspec.AppSpecProp(block, "cta_href")))
		}
		if t := appspec.AppSpecProp(block, "secondary_text"); t != "" {
			ctas = append(ctas, fmt.Sprintf("ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonSecondary})", tx(t), appspec.AppSpecProp(block, "secondary_href")))
		}
		actions := ""
		if len(ctas) > 0 {
			actions = ", Actions: []render.HTML{" + strings.Join(ctas, ", ") + "}"
		}
		image := appspec.AppSpecProp(block, "image")
		if image == "" {
			image = appspec.AppSpecProp(block, "media")
		}
		media := ""
		if image != "" {
			media = fmt.Sprintf(", Media: html.Image(html.ImageConfig{Src: %q, Alt: %s})", image, tx(title))
		}
		return fmt.Sprintf("ui.Hero(ui.HeroConfig{Eyebrow: %s, Title: %s, Subtitle: %s%s%s})", tx(appspec.AppSpecProp(block, "eyebrow")), tx(title), tx(appspec.AppSpecProp(block, "subtitle")), actions, media), true
	case "section":
		cfg := fmt.Sprintf("ui.SectionConfig{Ctx: ctx, Heading: %s, Eyebrow: %s, Description: %s, Label: %s, Class: %q, ID: %q}", tx(appspec.AppSpecProp(block, "heading")), tx(appspec.AppSpecProp(block, "eyebrow")), tx(appspec.AppSpecProp(block, "description")), tx(appspec.AppSpecProp(block, "label")), appspec.AppSpecProp(block, "class"), appspec.AppSpecProp(block, "id"))
		if len(block.Children) > 0 {
			wrap := "ui.Stack(ui.StackConfig{Align: ui.AlignStart}, " + childExprs() + ")"
			if appSpecSectionChildrenAreCards(block.Children) {
				wrap = "ui.Grid(ui.GridConfig{Min: \"16rem\"}, " + childExprs() + ")"
			}
			return "ui.Section(" + cfg + ", " + wrap + ")", true
		}
		return "ui.Section(" + cfg + ")", true
	case "card":
		cfg := fmt.Sprintf("ui.CardConfig{Heading: %s, Description: %s%s}", tx(appspec.AppSpecProp(block, "heading")), tx(appspec.AppSpecProp(block, "text")), appSpecCardHeadingLevel(screen, path))
		if len(block.Children) > 0 {
			return "ui.Card(" + cfg + ", " + childExprs() + ")", true
		}
		return "ui.Card(" + cfg + ")", true
	case "stat_row":
		return "ui.Grid(ui.GridConfig{Min: \"12rem\"}, " + childExprs() + ")", true
	case "stat_card":
		label := appspec.AppSpecProp(block, "label")
		if st, ok := appSpecStatSource(block); ok {
			return fmt.Sprintf("ui.StatCard(ui.StatCardConfig{Label: %s, Value: appUI.StatValue(ctx, %q, %q, %q, %q, %q)})", tx(label), st.entity, st.agg, st.field, st.filter, st.format), true
		}
		return fmt.Sprintf("ui.StatCard(ui.StatCardConfig{Label: %s, Value: %q})", tx(label), appspec.AppSpecProp(block, "value")), true
	case "bar_chart", "pie_chart", "line_chart":
		title := appspec.AppSpecProp(block, "title")
		if entity, groupBy, ok := appSpecChartSource(block); ok {
			var chart string
			switch kind {
			case "pie_chart":
				chart = fmt.Sprintf("ui.PieChart(ui.PieChartConfig{Ctx: ctx, Slices: appUI.GroupSlices(ctx, %q, %q)})", entity, groupBy)
			case "line_chart":
				chart = fmt.Sprintf("appUI.LineChart(ctx, %q, %q)", entity, groupBy)
			default:
				chart = fmt.Sprintf("ui.BarChart(ui.BarChartConfig{Ctx: ctx, Bars: appUI.GroupBars(ctx, %q, %q), ShowLabels: true})", entity, groupBy)
			}
			if title != "" {
				return fmt.Sprintf("ui.Card(ui.CardConfig{Heading: %s%s}, %s)", tx(title), appSpecCardHeadingLevel(screen, path), chart), true
			}
			return chart, true
		}
		return "", false
	case "link_button":
		v := "ui.ButtonPrimary"
		switch appspec.AppSpecProp(block, "variant") {
		case "secondary":
			v = "ui.ButtonSecondary"
		case "ghost":
			v = "ui.ButtonGhost"
		}
		return fmt.Sprintf("ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: %s})", tx(appspec.AppSpecProp(block, "label")), appspec.AppSpecProp(block, "href"), v), true
	case "callout":
		return fmt.Sprintf("ui.Callout(ui.CalloutConfig{Title: %s}, render.Text(%s))", tx(appspec.AppSpecProp(block, "title")), tx(block.Text)), true
	case "divider":
		return "ui.Divider(ui.DividerConfig{})", true
	case "markdown":
		return fmt.Sprintf("ui.Markdown(ui.MarkdownConfig{Ctx: ctx, Source: %s, Measure: true})", tx(block.Text)), true
	case "pricing":
		plans, _ := block.Props["plans"].([]any)
		cards := make([]string, 0, len(plans))
		for _, p := range plans {
			if pm, ok := p.(map[string]any); ok {
				cards = append(cards, appSpecPricingCardExpr(bp, pm))
			}
		}
		return "ui.Grid(ui.GridConfig{Min: \"16rem\"}, " + strings.Join(cards, ", ") + ")", true
	}
	return "", false
}

func appSpecPricingCardExpr(bp appspec.AppSpec, p map[string]any) string {
	s := func(k string) string { v, _ := p[k].(string); return v }
	tx := func(k string) string { return appSpecTx(bp, s(k)) }
	feats := ""
	if fl, ok := p["features"].([]any); ok && len(fl) > 0 {
		qs := make([]string, 0, len(fl))
		for _, f := range fl {
			if fs, ok := f.(string); ok {
				qs = append(qs, appSpecTx(bp, fs))
			}
		}
		feats = ", Features: []string{" + strings.Join(qs, ", ") + "}"
	}
	featured := ""
	if b, _ := p["featured"].(bool); b {
		featured = ", Featured: true"
	}
	return fmt.Sprintf("ui.PricingCard(ui.PricingCardConfig{Ctx: ctx, Name: %s, Price: %q, Period: %s, Description: %s%s, CTALabel: %s, CTAHref: %q%s})",
		tx("name"), s("price"), tx("period"), tx("description"), feats, tx("cta_text"), s("cta_href"), featured)
}

func renderAppSpecBlockForScreen(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) string {
	kind := block.Kind
	if kind == "" {
		kind = block.Type
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "login_form":
		return renderAppSpecLoginFormExpr(bp, block)
	case "signup_form":
		return renderAppSpecSignupFormExpr(bp, block)
	case "entity_form":
		if appspec.IsEditFormBlock(block) {
			return appSpecEditExpr(bp, screen, block, entityMap)
		}
		return appSpecEntityFormExpr(bp, screen, block, path, entityMap, apiBase)
	case "entity_detail":
		return appSpecDetailExpr(bp, screen, block)
	}
	if appspec.IsEntityListBlock(block) {
		return appSpecEntityListExpr(bp, screen, block)
	}
	if expr, ok := renderAppSpecCatalogBlock(bp, screen, block, path, entityMap, apiBase); ok {
		return expr
	}
	if appspec.AppSpecBlockUsesNodeRenderer(block) {
		return renderWrappedNodeBlock(bp, screen, block, path, entityMap, apiBase)
	}
	return renderPlainHTMLBlock(bp, block)
}

func renderWrappedNodeBlock(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) string {
	expr := renderAppSpecNodeExpressionForScreen(bp, screen, block, path, entityMap, apiBase)
	if block.Island != "" {
		return fmt.Sprintf("island.NewIsland(%q, nodeComponent{node: %s}).Render()", block.Island, expr)
	}
	if block.Widget != "" {
		return fmt.Sprintf("component.NewWidget(%q, nodeComponent{node: %s}).Render()", block.Widget, expr)
	}
	return "noderender.RenderTrustedNode(" + expr + ")"
}

var headingLevelByType = map[string]int{"h2": 2, "h3": 3, "h4": 4, "h5": 5, "h6": 6}

func renderPlainHTMLBlock(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	attrs := "nil"
	if block.Class != "" {
		attrs = fmt.Sprintf("map[string]string{\"class\": %q}", block.Class)
	}
	typ := strings.ToLower(block.Type)
	switch typ {
	case "", "text", "p", "paragraph":
		return fmt.Sprintf("html.Paragraph(html.TextConfig{Class: %q}, render.Text(%s))", block.Class, appSpecTx(bp, block.Text))
	case "heading", "h1", "h2", "h3", "h4", "h5", "h6":
		level := block.Level
		if level == 0 {
			if level = headingLevelByType[typ]; level == 0 {
				level = 1
			}
		}
		return fmt.Sprintf("html.Heading(html.HeadingConfig{Level: %d, Class: %q}, render.Text(%s))", level, block.Class, appSpecTx(bp, block.Text))
	case "link":
		text := appSpecTx(bp, block.Text)
		if block.Text == "" {
			text = strconv.Quote(block.Href)
		}
		return fmt.Sprintf("ui.Link(ui.LinkConfig{Href: %q, Text: %s, Class: %q})", block.Href, text, block.Class)
	case "section":
		return fmt.Sprintf("render.Tag(\"section\", %s, render.Text(%s))", attrs, appSpecTx(bp, block.Text))
	default:
		return fmt.Sprintf("html.Div(html.DivConfig{Class: %q}, render.Text(%s))", block.Class, appSpecTx(bp, block.Text))
	}
}

var appSpecNodeTextProps = map[string]bool{
	"text": true, "label": true, "title": true, "alt": true,
	"placeholder": true, "aria-label": true,
}

func appSpecChildNodeExpr(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) string {
	return renderAppSpecNodeExpressionForScreen(bp, screen, block, path, entityMap, apiBase)
}

func renderAppSpecNodeExpressionForScreen(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, path []int, entityMap map[string]framework.EntityDeclaration, apiBase string) string {
	kind := block.Kind
	if kind == "" {
		kind = block.Type
	}
	if kind == "" {
		kind = "div"
	}
	props := buildAppSpecNodeProps(bp, block)
	var sb strings.Builder
	fmt.Fprintf(&sb, "uinode.Node{Kind: %q", kind)
	if len(props) > 0 {
		if literal, err := renderGoLiteral(props); err == nil {
			sb.WriteString(", Props: " + literal)
		}
	}
	if len(block.Children) > 0 {
		sb.WriteString(", Children: []uinode.Node{")
		for i, child := range block.Children {
			if i > 0 {
				sb.WriteString(", ")
			}
			childPath := append(append([]int(nil), path...), i)
			sb.WriteString(appSpecChildNodeExpr(bp, screen, child, childPath, entityMap, apiBase))
		}
		sb.WriteString("}")
	}
	sb.WriteString("}")
	return sb.String()
}

func buildAppSpecNodeProps(bp appspec.AppSpec, block appspec.AppSpecBlock) map[string]any {
	props := make(map[string]any, len(block.Props)+4)
	for k, v := range block.Props {
		props[k] = v
	}
	for _, pair := range [][2]string{{"text", block.Text}, {"class", block.Class}, {"href", block.Href}} {
		if pair[1] != "" {
			props[pair[0]] = pair[1]
		}
	}
	if block.Level != 0 {
		props["level"] = int64(block.Level)
	}
	applyNodeActionProps(props, block.Actions)
	if bp.PhraseCollector() != nil {
		for _, k := range slices.Sorted(maps.Keys(props)) {
			if s, ok := props[k].(string); ok && s != "" && appSpecNodeTextProps[k] {
				props[k] = goExpr(appSpecTx(bp, s))
			}
		}
	}
	return props
}

func applyNodeActionProps(props map[string]any, actions []appspec.AppSpecAction) {
	setIfAbsent := func(k, v string) {
		if _, ok := props[k]; !ok {
			props[k] = v
		}
	}
	for i, action := range actions {
		event := appspec.AppSpecActionEvent(action)
		name := appSpecActionName(action)
		if i > 0 {
			setIfAbsent("data-action-"+event, name)
			continue
		}
		setIfAbsent("data-action", name)
		if event == "input" || event == "change" || event == "submit" {
			setIfAbsent("data-action-type", event)
		}
	}
}
