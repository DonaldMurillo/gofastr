package entityui

import (
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// The rows bind the whole query box, however its or is spelled. The box
// was grouped only when it held " or " with spaces, but the parser also
// reads `"zeta"or(...)`, so the row's and bound only the first operand
// and alpha, an open order, showed past the row status != "open"
// (2026-10-27 bug bash D27).
func TestFilterRowsBindUnspacedOr(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
	)
	b := x.ui.List("orders").QueryBox()
	q := url.Values{"rf": {"status"}, "ro": {"!="}, "rv": {"open"}, "filter": {`name = "zeta"or(name = "alpha")`}}
	h := listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
	if !strings.Contains(h, "zeta") {
		t.Fatalf("the filter matched nothing:\n%s", h)
	}
	if strings.Contains(h, ">alpha<") {
		t.Errorf("an open order showed past the row status != open:\n%s", h)
	}
	// With no row to join, the box's text comes back as typed, a bad
	// one included: it is grouped only beside rows.
	q = url.Values{"rf": {"status"}, "ro": {"="}, "rv": {""}, "filter": {`status =`}}
	h = listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
	if !strings.Contains(h, `value="status ="`) {
		t.Errorf("the box did not keep its text as typed:\n%s", h)
	}
}

// A term the rows would change on Apply stays in the box. The rows trim
// a value and drop an empty or over-long one, so a row drawn for
// name = "" or name = " zeta " lost the filter, or its spaces, when the
// page was applied unchanged (2026-10-27 bug bash D31).
func TestFilterRowsKeepUnrowableTerms(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
	)
	b := x.ui.List("orders").QueryBox()
	long := strings.Repeat("z", maxFilterRowValue+1)
	for _, v := range []string{"", " zeta ", long} {
		text := `name = "` + v + `"`
		h := listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(text)))
		if want := `value="` + strings.ReplaceAll(text, `"`, "&quot;") + `"`; !strings.Contains(h, want) {
			t.Errorf("filter %q: the box does not hold the term:\n%s", text, h)
		}
		if strings.Contains(h, `value="`+v+`"`) || strings.Contains(h, `value="`+strings.TrimSpace(v)+`"`) {
			t.Errorf("filter %q: the term was drawn as a row:\n%s", text, h)
		}
	}
	// A plain value is still a row.
	h := listHTML(t, b, x.ctx("/orders", "?filter="+url.QueryEscape(`name = "zeta"`)))
	if !strings.Contains(h, `value="zeta"`) {
		t.Errorf("a plain term is not a row:\n%s", h)
	}
}

// submitQueryBox is the query a browser sends when h's filter rows and
// box are applied as drawn.
func submitQueryBox(h string) url.Values {
	q := url.Values{}
	for _, m := range regexp.MustCompile(`(?s)<select[^>]*name="(rf|ro)"[^>]*>(.*?)</select>`).FindAllStringSubmatch(h, -1) {
		opts := regexp.MustCompile(`<option[^>]*>`).FindAllString(m[2], -1)
		i := max(slices.IndexFunc(opts, func(o string) bool { return strings.Contains(o, " selected") }), 0)
		q.Add(m[1], tagValue(opts[i]))
	}
	for _, m := range regexp.MustCompile(`<input[^>]*name="(rv|filter)"[^>]*>`).FindAllStringSubmatch(h, -1) {
		q.Add(m[1], tagValue(m[0]))
	}
	return q
}

func tagValue(tag string) string {
	if m := regexp.MustCompile(` value="([^"]*)"`).FindStringSubmatch(tag); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

// The box drew a row for every plain term while a submit reads ten, so a
// filter of eleven lost its last ones, and the rows they kept out came
// back, when the page was applied unchanged.
func TestFilterRowsKeepTermsPastTheCap(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
	)
	b := x.ui.List("orders").QueryBox()
	var terms []string
	for i := range maxFilterRows {
		terms = append(terms, `name != "x`+strconv.Itoa(i)+`"`)
	}
	q := url.Values{"filter": {strings.Join(append(terms, `name != "alpha"`), " and ")}}
	h := listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
	if strings.Contains(h, ">alpha<") || !strings.Contains(h, "zeta") {
		t.Fatalf("setup: the filter did not narrow the list:\n%s", h)
	}
	q = submitQueryBox(h)
	h = listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
	if strings.Contains(h, ">alpha<") {
		t.Fatalf("applying the page unchanged brought alpha back; it submitted %q and %q", q["rv"], q["filter"])
	}
	// The blank row is one a submit reads, and filling it again and again
	// never nests the filter past what the parser takes.
	for i := range 10 {
		q = submitQueryBox(h)
		last := len(q["rv"]) - 1
		q["rf"][last], q["ro"][last], q["rv"][last] = "name", "!=", "y"+strconv.Itoa(i)
		h = listHTML(t, b, x.ctx("/orders", "?"+q.Encode()))
		if strings.Contains(h, ">alpha<") || strings.Contains(h, i18nui.EntityFilterInvalidTitle.English()) {
			t.Fatalf("round %d lost the filter; it submitted %q and %q", i, q["rv"], q["filter"])
		}
		if !strings.Contains(h, "y"+strconv.Itoa(i)) {
			t.Fatalf("round %d ignored the row filled in; it submitted %q and %q", i, q["rv"], q["filter"])
		}
	}
}

// Terms past the drawn rows go back to the box as a group of their own,
// which put a filter at the parser's limit one node past it.
func TestFilterRowsKeepAFilterAtTheLimit(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"orders": ordersConfig()},
		map[string][]map[string]any{"orders": ordersRows()},
	)
	b := x.ui.List("orders").QueryBox()
	differ := func(prefix string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, `name != "`+prefix+strconv.Itoa(i)+`"`)
		}
		return out
	}
	terms := append(differ("x", maxFilterRows-1), `name != "alpha"`, "("+strings.Join(differ("g", 52), " or ")+")")
	h := listHTML(t, b, x.ctx("/orders", "?"+url.Values{"filter": {strings.Join(terms, " and ")}}.Encode()))
	for _, when := range []string{"as typed", "applied unchanged"} {
		if strings.Contains(h, ">alpha<") || !strings.Contains(h, "zeta") {
			t.Fatalf("%s: the filter of 64 nodes did not narrow the list; it submits %q", when, submitQueryBox(h)["filter"])
		}
		h = listHTML(t, b, x.ctx("/orders", "?"+submitQueryBox(h).Encode()))
	}
}
