package appgen

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func TestAriaParseEntryShapes(t *testing.T) {
	t.Parallel()
	src := `
- heading "Create account" [level=1]
- link "Docs: API":
  - /url: /docs/api
- 'button "Save: now"'
- checkbox "Remember me" [checked]
- paragraph: "Text: with colon"
- heading /Wel+come/ [level=2]
- list:
  - listitem: Coffee
`
	nodes, err := parseAriaSnapshot(src)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ Role, Name, Text string }
	var got []row
	for _, n := range nodes {
		got = append(got, row{n.Role, n.Name, n.Text})
	}
	want := []row{
		{"heading", "Create account", ""},
		{"link", "Docs: API", ""},
		{"button", "Save: now", ""},
		{"checkbox", "Remember me", ""},
		{"paragraph", "", "Text: with colon"},
		{"heading", "Wel+come", ""},
		{"list", "", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries:\n got %+v\nwant %+v", got, want)
	}
	if nodes[0].Attrs["level"] != "1" || nodes[3].Attrs["checked"] != "true" {
		t.Errorf("attrs: heading %v, checkbox %v", nodes[0].Attrs, nodes[3].Attrs)
	}
	if nodes[1].Props["url"] != "/docs/api" {
		t.Errorf("link /url property = %q", nodes[1].Props["url"])
	}
	if li := nodes[6].Children; len(li) != 1 || li[0].Text != "Coffee" {
		t.Errorf("list children = %+v", li)
	}
}

func TestAriaParseStripsControlBytes(t *testing.T) {
	t.Parallel()
	nodes, err := parseAriaSnapshot("- button \"Pay\\u202enow\\u001b[2J\"")
	if err != nil {
		t.Fatal(err)
	}
	if got := nodes[0].Name; got != "Paynow[2J" {
		t.Fatalf("name = %q, want bidi and ESC stripped", got)
	}
}

func TestAriaParseRejectsBadInput(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"not a list":     "heading \"x\"",
		"child of value": "- paragraph: hi\n  - text: nested",
		"orphan prop":    "- /url: /x",
		"open quote":     "- button \"Save",
		"open attr":      "- heading \"x\" [level=1",
		"no role":        "- \"\": x",
	}
	for name, src := range cases {
		if _, err := parseAriaSnapshot(src); err == nil {
			t.Errorf("%s: parsed %q without error", name, src)
		}
	}
	deep := strings.Builder{}
	for i := 0; i <= ariaSnapshotMaxDepth+1; i++ {
		deep.WriteString(strings.Repeat(" ", i*2) + "- generic:\n")
	}
	if _, err := parseAriaSnapshot(deep.String()); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Errorf("deep nesting: err = %v, want a depth error", err)
	}
}

func TestA11yMapsSignupToForm(t *testing.T) {
	t.Parallel()
	nodes, err := parseAriaSnapshot(`
- banner:
  - link "Acme":
    - /url: /
- main:
  - heading "Create account" [level=1]
  - generic:
    - text: "Email:"
    - textbox "Email"
  - checkbox "Remember me" [checked]
  - button "Sign up"
`)
	if err != nil {
		t.Fatal(err)
	}
	blocks, warnings := mapA11yToBlocks(nodes, "/signup")
	if len(blocks) != 2 {
		t.Fatalf("want page_header + form, got %+v", blocks)
	}
	if blocks[0].Kind != "page_header" || blocks[0].Props["title"] != "Create account" {
		t.Errorf("first block = %+v", blocks[0])
	}
	form := blocks[1]
	if form.Kind != "custom_form" || form.Props["action"] != "/signup" || form.Props["submit"] != "Sign up" {
		t.Fatalf("form = %+v", form)
	}
	var kinds []string
	for _, c := range form.Children {
		kinds = append(kinds, c.Kind)
	}
	if !reflect.DeepEqual(kinds, []string{"text_field", "checkbox"}) {
		t.Errorf("form fields = %v (the label text beside the textbox is dropped)", kinds)
	}
	if form.Children[1].Props["checked"] != true || form.Children[0].Props["name"] != "email" {
		t.Errorf("field props: %+v", form.Children)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "banner") {
		t.Errorf("warnings = %q, want the skipped banner", warnings)
	}
}

func TestA11yMapsTableListNav(t *testing.T) {
	t.Parallel()
	nodes, err := parseAriaSnapshot(`
- navigation "Sections":
  - list:
    - listitem:
      - link "Intro":
        - /url: "#intro"
    - listitem:
      - link "Bad":
        - /url: javascript:alert(1)
- table "Users":
  - rowgroup:
    - row "Name Role":
      - columnheader "Name"
      - columnheader "Role"
  - rowgroup:
    - row "Ada Admin":
      - cell "Ada"
      - cell "Admin"
- list:
  - listitem: Coffee
  - listitem: Tea
- img "Logo"
- radiogroup "Plan":
  - radio "Free" [checked]
  - radio "Pro"
`)
	if err != nil {
		t.Fatal(err)
	}
	blocks, warnings := mapA11yToBlocks(nodes, "/x")
	var kinds []string
	for _, b := range blocks {
		kinds = append(kinds, b.Kind)
	}
	if !reflect.DeepEqual(kinds, []string{"nav_links", "data_table", "item_list", "custom_form"}) {
		t.Fatalf("kinds = %v", kinds)
	}
	if blocks[0].Props["label"] != "Sections" {
		t.Errorf("nav label = %v, want the landmark's name", blocks[0].Props["label"])
	}
	nav := blocks[0].Children
	if len(nav) != 2 || nav[0].Href != "#intro" || nav[1].Href != "#" {
		t.Errorf("nav links = %+v (the javascript: href must be dropped)", nav)
	}
	tbl := blocks[1].Props
	if !reflect.DeepEqual(tbl["columns"], []any{"Name", "Role"}) || !reflect.DeepEqual(tbl["rows"], []any{[]any{"Ada", "Admin"}}) {
		t.Errorf("table props = %+v", tbl)
	}
	if got := blocks[2].Children; len(got) != 2 || got[1].Text != "Tea" {
		t.Errorf("list items = %+v", got)
	}
	radio := blocks[3].Children[0]
	if radio.Kind != "radio_group" || radio.Props["legend"] != "Plan" {
		t.Errorf("radio group = %+v", radio)
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"unsafe href", "img"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings missing %q:\n%s", want, joined)
		}
	}
}

func TestA11yFieldNamesUnique(t *testing.T) {
	m := newA11yMapper("/x")
	got := []string{m.fieldName("Email"), m.fieldName("E-mail"), m.fieldName("Email"), m.fieldName("2FA code"), m.fieldName("☃"),
		m.fieldName("a"), m.fieldName("a"), m.fieldName("a 2")}
	want := []string{"email", "e_mail", "email_2", "field_2fa_code", "field", "a", "a_2", "a_2_2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

func a11yMap(t *testing.T, src string) ([]appspec.AppSpecBlock, string) {
	t.Helper()
	nodes, err := parseAriaSnapshot(src)
	if err != nil {
		t.Fatal(err)
	}
	blocks, warnings := mapA11yToBlocks(nodes, "/x")
	return blocks, strings.Join(warnings, "\n")
}

// a11yFind collects every block of a kind, at any depth.
func a11yFind(blocks []appspec.AppSpecBlock, kind string) []appspec.AppSpecBlock {
	var out []appspec.AppSpecBlock
	for _, b := range blocks {
		if b.Kind == kind {
			out = append(out, b)
		}
		out = append(out, a11yFind(b.Children, kind)...)
	}
	return out
}

func TestA11yHelpTextKeepsOneForm(t *testing.T) {
	blocks, _ := a11yMap(t, `- main:
  - heading "Sign up" [level=1]
  - generic:
    - generic:
      - text: Email
      - textbox "Email"
      - paragraph: We never share your email.
    - generic:
      - text: Password
      - textbox "Password"
      - text: At least 8 characters.
    - button "Create account"
  - paragraph:
    - text: Already a member?
    - link "Sign in":
      - /url: /login
`)
	forms := a11yFind(blocks, "custom_form")
	if len(forms) != 1 {
		t.Fatalf("want one form, got %d: %+v", len(forms), blocks)
	}
	if forms[0].Props["submit"] != "Create account" || forms[0].Props["hide_submit"] != nil {
		t.Errorf("form props = %+v, want the button as its submit", forms[0].Props)
	}
	if n := len(a11yFind(blocks, "action_button")); n != 0 {
		t.Errorf("%d stray buttons outside the form", n)
	}
	var texts []string
	for _, c := range forms[0].Children {
		if c.Type == "text" {
			texts = append(texts, c.Text)
		}
	}
	if !reflect.DeepEqual(texts, []string{"We never share your email.", "At least 8 characters."}) {
		t.Errorf("help text in the form = %q", texts)
	}
}

func TestA11yFormsNeverNest(t *testing.T) {
	blocks, warnings := a11yMap(t, `- form "Checkout":
  - textbox "Full name"
  - group "Shipping":
    - radio "Fast"
    - radio "Slow" [checked]
  - group "Billing address":
    - textbox "Street"
    - form "Inner":
      - textbox "City"
  - button "Pay"
`)
	if n := len(a11yFind(blocks, "custom_form")); n != 1 {
		t.Fatalf("want 1 form, got %d: %+v", n, blocks)
	}
	radios := a11yFind(blocks, "radio_group")
	if len(radios) != 1 || radios[0].Props["legend"] != "Shipping" {
		t.Errorf("radio group = %+v, want the fieldset's name as legend", radios)
	}
	if strings.Contains(warnings, "Choose one") {
		t.Errorf("legend fallback used: %s", warnings)
	}
	if !strings.Contains(warnings, "inside another form") {
		t.Errorf("nested form not reported: %s", warnings)
	}
}

func TestA11yFieldsetJoinsImplicitForm(t *testing.T) {
	t.Parallel()
	blocks, _ := a11yMap(t, `- textbox "Name"
- group "Size":
  - text: Size
  - radio "S"
  - radio "M"
- button "Order"
`)
	if len(blocks) != 1 || blocks[0].Kind != "custom_form" || blocks[0].Props["submit"] != "Order" {
		t.Fatalf("blocks = %+v, want one form holding the fieldset", blocks)
	}
}

func TestA11yUnnamedRadiosSkipGroup(t *testing.T) {
	blocks, warnings := a11yMap(t, `- heading "Pick" [level=1]
- radiogroup "Size":
  - radio
  - radio
- radiogroup
`)
	if n := len(a11yFind(blocks, "radio_group")); n != 0 {
		t.Errorf("emitted %d radio groups with no options", n)
	}
	if !strings.Contains(warnings, "no named radios") {
		t.Errorf("warnings = %s", warnings)
	}
}

func TestA11yDuplicateRadioValues(t *testing.T) {
	blocks, _ := a11yMap(t, `- radiogroup "Agree":
  - radio "Yes"
  - radio "Yes"
`)
	rg := a11yFind(blocks, "radio_group")
	if len(rg) != 1 {
		t.Fatalf("blocks = %+v", blocks)
	}
	choices, err := appspec.AppSpecChoices(rg[0])
	if err != nil || len(choices) != 2 || choices[0].Value == choices[1].Value {
		t.Errorf("choices = %+v, %v; want distinct values", choices, err)
	}
}

func TestA11yAlertKeepsBody(t *testing.T) {
	t.Parallel()
	blocks, _ := a11yMap(t, `- alert "Note": Trial ends in 14 days.
- alert: Saved.
`)
	if blocks[0].Text != "Trial ends in 14 days." || blocks[0].Props["title"] != "Note" {
		t.Errorf("named alert = %+v", blocks[0])
	}
	if blocks[1].Text != "Saved." || blocks[1].Props["title"] != "" {
		t.Errorf("plain alert = %+v", blocks[1])
	}
}

func TestA11yTablesGetDistinctIDs(t *testing.T) {
	blocks, warnings := a11yMap(t, `- table:
  - row:
    - cell "a"
- table:
  - row:
    - cell "b"
- table "Users":
  - row:
    - cell "c"
- table "Users":
  - row:
    - cell "d"
`)
	tables := a11yFind(blocks, "data_table")
	if len(tables) != 4 {
		t.Fatalf("tables = %+v", tables)
	}
	if tables[0].Props["caption_hidden"] != true {
		t.Errorf("stand-in caption shown on screen: %+v", tables[0].Props)
	}
	ids := map[string]bool{}
	for _, tb := range tables {
		id := appspec.AppSpecProp(tb, "id")
		if id == "" {
			id = "caption:" + strings.ToLower(appspec.AppSpecProp(tb, "caption"))
		}
		if ids[id] {
			t.Errorf("two tables share %q", id)
		}
		ids[id] = true
	}
	if !strings.Contains(warnings, "no accessible name") {
		t.Errorf("unnamed table not reported: %s", warnings)
	}
}

func TestA11yTablesWithAlikeCaptionsGetDistinctIDs(t *testing.T) {
	var src strings.Builder
	for _, caption := range []string{"Users", "Users!", "Users 2", "users", "表", "表", "図", "図"} {
		fmt.Fprintf(&src, "- table %q:\n  - row:\n    - cell \"a\"\n", caption)
	}
	blocks, _ := a11yMap(t, src.String())
	owner := map[string]string{}
	for _, tb := range a11yFind(blocks, "data_table") {
		caption := appspec.AppSpecProp(tb, "caption")
		id := headless.TableProps{ID: appspec.AppSpecProp(tb, "id"), Caption: caption}.CaptionID()
		if other, taken := owner[id]; taken {
			t.Errorf("tables %q and %q share the element id %q", other, caption, id)
		}
		owner[id] = caption
	}
}

func TestA11yOptionsWithOneLabelGetDistinctValues(t *testing.T) {
	blocks, _ := a11yMap(t, `- combobox "City":
  - option "Springfield"
  - option "Springfield" [selected]
  - option "Springfield 2"
`)
	sel := a11yFind(blocks, "select_field")
	if len(sel) != 1 {
		t.Fatalf("blocks = %+v", blocks)
	}
	choices, err := appspec.AppSpecChoices(sel[0])
	if err != nil || len(choices) != 3 {
		t.Fatalf("choices = %+v, %v", choices, err)
	}
	chosen := 0
	for _, c := range choices {
		if c.Value == choices[1].Value {
			chosen++
		}
	}
	if chosen != 1 || !choices[1].On || choices[1].Label != "Springfield" {
		t.Errorf("%d options hold the selected value: %+v", chosen, choices)
	}
}

func TestA11yLossyMappingsWarn(t *testing.T) {
	t.Parallel()
	_, warnings := a11yMap(t, `- navigation "Pager":
  - button "Previous page"
  - text: Page 2 of 9
  - link "Next":
    - /url: /p/3
- table "Users":
  - row:
    - cell:
      - link "Ada":
        - /url: /users/1
- textbox "Email": ada@example.com
- radiogroup "Size":
  - radio "S"
  - text: Pick one
`)
	for _, want := range []string{"Previous page", "Page 2 of 9", "links or buttons", "ada@example.com", "Pick one"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings miss %q:\n%s", want, warnings)
		}
	}
}

func TestA11yHeadingLevels(t *testing.T) {
	t.Parallel()
	blocks, warnings := a11yMap(t, `- region "Intro":
  - heading "Welcome" [level=1]
  - paragraph: Hi.
- heading [level=2]
- heading "Again" [level=1]
`)
	if blocks[0].Kind != "page_header" || blocks[0].Props["title"] != "Welcome" {
		t.Fatalf("first block = %+v, want the region's h1 as page header", blocks[0])
	}
	if blocks[1].Kind != "section" || blocks[1].Props["label"] != "Intro" {
		t.Errorf("section = %+v", blocks[1])
	}
	last := blocks[len(blocks)-1]
	if last.Type != "heading" || last.Level != 2 || last.Text != "Again" {
		t.Errorf("second h1 = %+v, want level 2", last)
	}
	if len(blocks) != 3 || !strings.Contains(warnings, "no text") {
		t.Errorf("empty heading kept: %+v\n%s", blocks, warnings)
	}
}

func TestA11yNestedListStacks(t *testing.T) {
	t.Parallel()
	blocks, _ := a11yMap(t, `- list:
  - listitem:
    - text: Fruit
    - list:
      - listitem: Apple
`)
	item := blocks[0].Children[0]
	if item.Kind != "stack" {
		t.Errorf("list item with a sub-list = %+v, want a stack", item)
	}
}

func TestAriaErrorsQuoteInput(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		"- button \"\x1b]0;pwned\x07 \u202e x",
		"- button \"a\\q\"",
		"- heading /" + strings.Repeat("x", 1<<20),
	} {
		_, err := parseAriaSnapshot(src)
		if err == nil {
			t.Fatalf("parsed %q", src[:20])
		}
		msg := err.Error()
		if strings.ContainsAny(msg, "\x1b\x07\u202e") || len(msg) > 300 {
			t.Errorf("error carries raw input (%d bytes): %q", len(msg), msg[:cli.Min(len(msg), 120)])
		}
	}
}

func TestAriaParseBOMAndBareCR(t *testing.T) {
	t.Parallel()
	nodes, err := parseAriaSnapshot("\uFEFF- heading \"A\" [level=1]\r- paragraph: b\r")
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %+v, err = %v", nodes, err)
	}
}

func TestAriaParseNodeCap(t *testing.T) {
	t.Parallel()
	src := strings.Repeat("- text: x\n", ariaSnapshotMaxNodes+1)
	if _, err := parseAriaSnapshot(src); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("err = %v, want the node cap", err)
	}
}

func TestA11ySnapshotSizeCap(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "big.yml")
	big := strings.Repeat("- text: x\n", a11ySnapshotMaxBytes/10+1)
	if err := os.WriteFile(path, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a11yScreenBody(path, "/x", true); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("err = %v, want the size cap", err)
	}
}

func TestA11yJSONModeKeepsWarningsOffStdout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snap.yml")
	if err := os.WriteFile(path, []byte("- heading \"Hi\" [level=1]\n- textbox \"Email\": ada@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, jsonMode := range []bool{false, true} {
		out := clitest.CovT_capStdout(t, func() {
			if _, err := a11yScreenBody(path, "/x", jsonMode); err != nil {
				t.Fatal(err)
			}
		})
		if got := strings.Contains(out, "ada@example.com"); got == jsonMode {
			t.Errorf("json=%v: warning on stdout = %v:\n%s", jsonMode, got, out)
		}
	}
}

func TestA11ySnapshotLimitsAreTheStatedNumbers(t *testing.T) {
	t.Parallel()
	if a11ySnapshotMaxBytes != 4<<20 || ariaSnapshotMaxDepth != 128 || ariaSnapshotMaxNodes != 50000 {
		t.Errorf("limits are %d bytes, depth %d, %d entries; the rule states 4 MiB, 128 and 50,000", a11ySnapshotMaxBytes, ariaSnapshotMaxDepth, ariaSnapshotMaxNodes)
	}
}

func TestAriaErrorQuoteIsCutToSixtyRunes(t *testing.T) {
	t.Parallel()
	_, err := parseAriaSnapshot("- heading /" + strings.Repeat("é", 100))
	if err == nil {
		t.Fatal("parsed an unterminated regex name")
	}
	if want := `"heading /` + strings.Repeat("é", 60-len("heading /")) + `"…`; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want the input quoted and cut to 60 runes", err)
	}
	if got := ariaQuote(strings.Repeat("é", 100)); got != `"`+strings.Repeat("é", 60)+`"…` {
		t.Errorf("a 100-rune input quotes as %q, want it cut to 60 runes", got)
	}
	if got := ariaQuote(strings.Repeat("x", 60)); got != `"`+strings.Repeat("x", 60)+`"` {
		t.Errorf("a 60-rune input was cut: %q", got)
	}
}
