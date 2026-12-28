package appspec

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

var appSpecControlKinds = map[string]bool{
	"action_button": true, "custom_form": true, "text_field": true,
	"number_field": true, "checkbox": true, "switch": true,
	"select_field": true, "radio_group": true, "data_table": true,
	"item_list": true, "nav_links": true,
}

func AppSpecControlKind(kind string) bool {
	return appSpecControlKinds[strings.ToLower(strings.TrimSpace(kind))]
}

type appSpecChoice struct {
	Label, Value string
	On           bool
}

// AppSpecChoices reads an options prop: a list of strings or of {label, value, selected|checked} maps.
func AppSpecChoices(b AppSpecBlock) ([]appSpecChoice, error) {
	raw, ok := b.Props["options"]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("options must be a list")
	}
	out := make([]appSpecChoice, 0, len(list))
	for i, item := range list {
		c, err := decodeAppSpecChoice(i, item)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func decodeAppSpecChoice(i int, item any) (appSpecChoice, error) {
	var c appSpecChoice
	switch v := item.(type) {
	case string:
		c.Label = v
	case map[string]any:
		var err error
		if c, err = decodeAppSpecChoiceMap(i, v); err != nil {
			return appSpecChoice{}, err
		}
	default:
		return appSpecChoice{}, fmt.Errorf("options[%d] must be a string or a {label, value} map", i)
	}
	if strings.TrimSpace(c.Label) == "" {
		return appSpecChoice{}, fmt.Errorf("options[%d] needs a label", i)
	}
	if c.Value == "" {
		c.Value = c.Label
	}
	return c, nil
}

func decodeAppSpecChoiceMap(i int, v map[string]any) (appSpecChoice, error) {
	label, lok := v["label"].(string)
	value, vok := v["value"].(string)
	if _, present := v["value"]; present && !vok {
		return appSpecChoice{}, fmt.Errorf("options[%d].value must be a string", i)
	}
	if !lok {
		return appSpecChoice{}, fmt.Errorf("options[%d].label must be a string", i)
	}
	c := appSpecChoice{Label: label, Value: value}
	for _, key := range []string{"selected", "checked"} {
		if on, present := v[key]; present {
			flag, ok := on.(bool)
			if !ok {
				return appSpecChoice{}, fmt.Errorf("options[%d].%s must be true or false", i, key)
			}
			c.On = c.On || flag
		}
	}
	return c, nil
}

// AppSpecStringList reads a list-of-strings prop.
func AppSpecStringList(b AppSpecBlock, key string) ([]string, error) {
	raw, ok := b.Props[key]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list", key)
	}
	out := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d] must be a string", key, i)
		}
		out[i] = s
	}
	return out, nil
}

// AppSpecTableRows reads data_table rows: a list of lists of strings.
func AppSpecTableRows(b AppSpecBlock) ([][]string, error) {
	raw, ok := b.Props["rows"]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("rows must be a list of lists")
	}
	out := make([][]string, len(list))
	for i, row := range list {
		cells, err := AppSpecStringList(AppSpecBlock{Props: map[string]any{"row": row}}, "row")
		if err != nil {
			return nil, fmt.Errorf("rows[%d]: %w", i, err)
		}
		out[i] = cells
	}
	return out, nil
}

type controlCheck struct {
	screen, kind string
	b            AppSpecBlock
}

func (c controlCheck) fail(format string, args ...any) error {
	return fmt.Errorf("app spec: screen %q %s %s", c.screen, c.kind, fmt.Sprintf(format, args...))
}

func (c controlCheck) need(keys ...string) error {
	for _, k := range keys {
		if strings.TrimSpace(AppSpecProp(c.b, k)) == "" {
			return c.fail("requires %s", k)
		}
	}
	return nil
}

func (c controlCheck) oneOf(key string, values ...string) error {
	v := AppSpecProp(c.b, key)
	if v == "" {
		return nil
	}
	for _, ok := range values {
		if asciicase.Lower(v) == ok {
			return nil
		}
	}
	return c.fail("%s %q must be one of %s", key, v, strings.Join(values, ", "))
}

func validateAppSpecControlBlock(screenName, kind string, b AppSpecBlock) error {
	c := controlCheck{screen: screenName, kind: kind, b: b}
	switch kind {
	case "action_button":
		if err := c.need("label"); err != nil {
			return err
		}
		if err := c.oneOf("variant", "primary", "secondary", "ghost", "danger"); err != nil {
			return err
		}
		return c.oneOf("type", "button", "submit", "reset")
	case "text_field", "number_field", "checkbox", "switch":
		return c.need("label", "name")
	case "select_field", "radio_group":
		return c.validateChoiceControl()
	case "custom_form":
		return c.validateCustomForm()
	case "data_table":
		return c.validateDataTable()
	case "nav_links":
		return c.need("label")
	}
	return nil
}

func (c controlCheck) validateChoiceControl() error {
	label := "label"
	if c.kind == "radio_group" {
		label = "legend"
	}
	if err := c.need(label, "name"); err != nil {
		return err
	}
	choices, err := AppSpecChoices(c.b)
	if err != nil {
		return c.fail("%v", err)
	}
	if len(choices) == 0 {
		return c.fail("requires options")
	}
	return nil
}

func (c controlCheck) validateCustomForm() error {
	if err := c.need("action"); err != nil {
		return err
	}
	if action := AppSpecProp(c.b, "action"); !urlsafe.OK(action, urlsafe.Anchor) {
		return c.fail("action %q is not a safe form action: use an http(s) or root-relative URL", action)
	}
	if appSpecBlocksHaveCustomForm(c.b.Children) {
		return c.fail("cannot hold another custom_form: HTML forms do not nest")
	}
	return c.oneOf("method", "get", "post")
}

func (c controlCheck) validateDataTable() error {
	columns, err := AppSpecStringList(c.b, "columns")
	if err != nil {
		return c.fail("%v", err)
	}
	if len(columns) == 0 {
		return c.fail("requires columns")
	}
	if AppSpecBoolProp(c.b, "caption_hidden") && strings.TrimSpace(AppSpecProp(c.b, "caption")) == "" {
		return c.fail("caption_hidden needs a caption: the caption names the table for assistive technology")
	}
	rows, err := AppSpecTableRows(c.b)
	if err != nil {
		return c.fail("%v", err)
	}
	for i, r := range rows {
		if len(r) > len(columns) {
			return c.fail("rows[%d] has %d cells for %d columns", i, len(r), len(columns))
		}
	}
	return nil
}

func normalizeControlProps(kind string, props map[string]any) map[string]any {
	defaults := map[string]string{}
	switch kind {
	case "action_button":
		defaults = map[string]string{"variant": "primary", "type": "button"}
	case "nav_links":
		defaults = map[string]string{"gap": "md"}
	default:
		return props
	}
	for key, fallback := range defaults {
		if value, ok := props[key].(string); ok {
			value = asciicase.Lower(value)
			if value == "" || value == fallback {
				delete(props, key)
			} else {
				props[key] = value
			}
		}
	}
	if len(props) == 0 {
		return nil
	}
	return props
}

func appSpecBlocksHaveCustomForm(blocks []AppSpecBlock) bool {
	for _, b := range blocks {
		if strings.EqualFold(strings.TrimSpace(b.Kind), "custom_form") || appSpecBlocksHaveCustomForm(b.Children) {
			return true
		}
	}
	return false
}
