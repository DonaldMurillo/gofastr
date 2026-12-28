package appspec

import (
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func validateCatalogRequired(screenName, kind string, block AppSpecBlock) error {
	if err := validateCatalogText(screenName, kind, block); err != nil {
		return err
	}
	c := catalogCheck{screen: screenName, kind: kind, block: block}
	switch kind {
	case "stat_card":
		return c.statCard()
	case "link_button":
		if err := c.need("label"); err != nil {
			return err
		}
		return c.link("href")
	case "page_header":
		return c.need("title")
	case "hero":
		return c.hero()
	case "callout":
		if strings.TrimSpace(AppSpecProp(block, "title")) == "" && strings.TrimSpace(block.Text) == "" {
			return fmt.Errorf("app spec: screen %q callout block needs props.title or text: headless.Alert refuses to render a callout that says nothing", screenName)
		}
	case "pricing":
		return c.pricing()
	case "markdown":
		if strings.TrimSpace(block.Text) == "" {
			return fmt.Errorf("app spec: screen %q markdown block text is required: ui.Markdown refuses to render without it", screenName)
		}
	}
	return nil
}

type catalogCheck struct {
	screen, kind string
	block        AppSpecBlock
}

func (c catalogCheck) need(key string) error {
	if s, _ := c.block.Props[key].(string); strings.TrimSpace(s) == "" {
		return fmt.Errorf("app spec: screen %q %s block %s is required: the component refuses to render without it", c.screen, c.kind, key)
	}
	return nil
}

func (c catalogCheck) link(key string) error {
	if err := c.need(key); err != nil {
		return err
	}
	if h, _ := c.block.Props[key].(string); !buttonLinkOK(h) {
		return fmt.Errorf("app spec: screen %q %s block %s %q is not a safe link: use an http(s), mailto, fragment or root-relative URL", c.screen, c.kind, key, h)
	}
	return nil
}

func buttonLinkOK(href string) bool {
	return urlsafe.OK(href, urlsafe.Anchor) && ui.CheckLinkButtonHref(href) == nil
}

func (c catalogCheck) statCard() error {
	if err := c.need("label"); err != nil {
		if c.block.Text != "" {
			return fmt.Errorf("%w (text: %q is the entity_list heading key; a stat_card reads props.label)", err, c.block.Text)
		}
		return err
	}
	if _, sourced := c.block.Props["source"].(map[string]any); sourced {
		return nil
	}
	return c.need("value")
}

func (c catalogCheck) hero() error {
	for _, cta := range [][2]string{{"cta_text", "cta_href"}, {"secondary_text", "secondary_href"}} {
		if s, _ := c.block.Props[cta[0]].(string); s == "" {
			continue
		}
		if err := c.link(cta[1]); err != nil {
			return err
		}
	}
	return nil
}

func (c catalogCheck) pricing() error {
	plans, _ := c.block.Props["plans"].([]any)
	for i, p := range plans {
		plan, _ := p.(map[string]any)
		if err := c.pricingText(i+1, plan); err != nil {
			return err
		}
		if err := c.pricingLink(i+1, plan); err != nil {
			return err
		}
	}
	return nil
}

func (c catalogCheck) pricingText(n int, plan map[string]any) error {
	for _, key := range []string{"name", "price", "period", "description", "cta_text", "cta_href"} {
		if v := plan[key]; v != nil && !isText(v) {
			return fmt.Errorf("app spec: screen %q pricing block plan %d %s must be text; quote %v", c.screen, n, key, v)
		}
	}
	features := plan["features"]
	if features == nil {
		return nil
	}
	list, isList := features.([]any)
	if !isList {
		return fmt.Errorf("app spec: screen %q pricing block plan %d features must be a list of text", c.screen, n)
	}
	for j, f := range list {
		if !isText(f) {
			return fmt.Errorf("app spec: screen %q pricing block plan %d features entry %d must be text; quote %v", c.screen, n, j+1, f)
		}
	}
	return nil
}

func isText(v any) bool {
	_, ok := v.(string)
	return ok
}

func (c catalogCheck) pricingLink(n int, plan map[string]any) error {
	label, _ := plan["cta_text"].(string)
	h, _ := plan["cta_href"].(string)
	switch {
	case label == "" && h == "":
		return nil
	case strings.TrimSpace(h) == "":
		return fmt.Errorf("app spec: screen %q pricing block plan %d cta_href is required with cta_text: the component refuses to render without it", c.screen, n)
	case !buttonLinkOK(h):
		return fmt.Errorf("app spec: screen %q pricing block plan %d cta_href %q is not a safe link: use an http(s), mailto, fragment or root-relative URL", c.screen, n, h)
	default:
		return nil
	}
}

var catalogTextProps = map[string][]string{
	"page_header": {"title", "eyebrow", "subtitle"},
	"hero":        {"eyebrow", "title", "subtitle", "cta_text", "cta_href", "secondary_text", "secondary_href", "image", "media"},
	"section":     {"heading", "eyebrow", "description", "label", "class", "id"},
	"card":        {"heading", "text"},
	"stat_card":   {"label", "value"},
	"bar_chart":   {"title"},
	"pie_chart":   {"title"},
	"line_chart":  {"title"},
	"link_button": {"label", "href", "variant"},
	"callout":     {"title"},
}

// CatalogTextProps returns the props a catalog kind takes as text.
func CatalogTextProps(kind string) []string {
	return slices.Clone(catalogTextProps[kind])
}

func validateCatalogText(screenName, kind string, block AppSpecBlock) error {
	for _, key := range catalogTextProps[kind] {
		if _, sourced := block.Props["source"].(map[string]any); sourced && kind == "stat_card" && key == "value" {
			continue
		}
		if v, ok := block.Props[key]; ok && v != nil {
			if _, isText := v.(string); !isText {
				return fmt.Errorf("app spec: screen %q %s block %s must be text; quote %v", screenName, kind, key, v)
			}
		}
	}
	return nil
}
