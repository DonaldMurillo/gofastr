package docs

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The runtime attribute tables in content/runtime-contract.md are the single
// source of truth for the UI/runtime contract (data-cui-*, data-hui-*,
// data-fui-*, data-search-* and the rest).

// attrToken is one attribute name in a table row's first cell. A trailing
// `*` or `-*` names a family (`data-hui-sortable-s-*`) and is part of the
// token, so a family row is matched as a family.
var attrToken = regexp.MustCompile(`data-[a-z0-9]+(?:-[a-z0-9]+)*(?:-?\*)?`)

// An enum value may contain an escaped Markdown pipe. Splitting on every
// pipe drops the rest of that cell, including any later attributes.
var attrFirstCell = regexp.MustCompile(`^\| ((?:\\.|[^|\\])*)\|`)

func attrCell(line string) string {
	if !strings.HasPrefix(line, "| `data-") {
		return ""
	}
	m := attrFirstCell.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	return m[1]
}

// rowAttrs returns the attribute names leading each attribute-table row.
func rowAttrs(doc string) []string {
	var out []string
	for ln := range strings.SplitSeq(doc, "\n") {
		out = append(out, attrToken.FindAllString(attrCell(ln), -1)...)
	}
	return out
}

// mentions reports whether doc names attr as a whole token: not as the
// prefix of a longer attribute (data-cui-compute in data-cui-computed).
func mentions(doc, attr string) bool {
	re := regexp.MustCompile(regexp.QuoteMeta(attr) + `(?:[^a-z0-9*-]|$)`)
	return re.MatchString(doc)
}

func readRuntimeContract(t *testing.T) string {
	t.Helper()
	embedded, err := Get("runtime-contract")
	if err != nil {
		t.Fatalf("embedded runtime-contract doc missing: %v", err)
	}
	return string(embedded)
}

// missingFrom lists the attributes leading a row of src that dst never
// names as a whole token.
func missingFrom(src, dst string) []string {
	var missing []string
	for _, attr := range rowAttrs(src) {
		if !mentions(dst, attr) {
			missing = append(missing, attr)
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}

// singleBraceFill is a `{name}` token: the runtime modules fill `{{name}}`
// (i18n's placeholder spelling), so a row that writes single braces tells
// a host to hand-write an attribute whose placeholder is never replaced.
// A path parameter (`/orders/{id}`) is not a fill token.
var singleBraceFill = regexp.MustCompile(`(?:^|[^{/$])\{([a-z][A-Za-z0-9_]*)\}(?:[^}]|$)`)

// printfFill is a Go verb standing in for a fill token.
var printfFill = regexp.MustCompile(`%[sdvq]`)

// TestAttrRowsSpellDoubleBraceFills fails on an attribute-table row that
// spells a fill token `{x}` or `%s` where the module replaces `{{x}}`.
func TestAttrRowsSpellDoubleBraceFills(t *testing.T) {
	const name = "framework/docs/content/runtime-contract.md"
	for i, ln := range strings.Split(readRuntimeContract(t), "\n") {
		if !strings.HasPrefix(ln, "| `data-") {
			continue
		}
		if m := singleBraceFill.FindStringSubmatch(ln); m != nil {
			t.Errorf("%s:%d: fill token {%s} — the modules replace {{%s}}", name, i+1, m[1], m[1])
		}
		if m := printfFill.FindString(ln); m != "" {
			t.Errorf("%s:%d: fill token %s — the modules replace {{name}} tokens, not printf verbs", name, i+1, m)
		}
	}
}
