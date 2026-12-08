package analyzers_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestKitMediaWidth(t *testing.T) {
	const kit = "framework/ui/probe.go"
	ds := fixture(t, map[string]string{
		kit: "package ui\nconst css = `\n@layer kit {\n@media (900px >= width) { .probe { display: grid } }\n" +
			"@container (width < 900px) { .probe { display: block } }\n" +
			"/* @media (min-width: 700px) { .probe {} } */\n" +
			"@media (forced-colors: active) { .probe {} }\n}`\n",
	})
	if got := rules(ds)[contracts.RuleRawMediaWidth]; got != 1 {
		t.Fatalf("want one raw viewport width diagnostic, got %d: %+v", got, ds)
	}
	d := assertHas(t, ds, contracts.RuleRawMediaWidth)
	if d.File != kit || d.Line != 4 || d.Column != 9 {
		t.Errorf("diagnostic points to %s:%d:%d, want %s:4:9", d.File, d.Line, d.Column, kit)
	}
}

func TestKitBuilderMediaWidth(t *testing.T) {
	const kit = "framework/ui/probe.go"
	ds := fixture(t, map[string]string{
		kit: "package ui\nfunc create(sheet *StyleSheet) {\n\tsheet.Media(\"(max-width: 760px)\", func(*StyleSheet){})\n}\n",
	})
	d := assertHas(t, ds, contracts.RuleRawMediaWidth)
	if d.File != kit || d.Line != 3 || d.Column != 27 {
		t.Errorf("diagnostic points to %s:%d:%d, want %s:3:27", d.File, d.Line, d.Column, kit)
	}
}

func TestKitMediaWidthAcrossGoConcatenation(t *testing.T) {
	const kit = "framework/ui/probe.go"
	ds := fixture(t, map[string]string{kit: `package ui
const fixed = "@media (max-width: " + "600px" + ") { .probe {} }"
func adaptive(width string) string {
	return "@media (width <= " + width + ") { .probe {} }"
}
const allowed = "@container (width <= " + "600px" + ") { .probe {} }"
const named = "@media (--above-" + "md" + ") { .probe {} }"
func builder(sheet *StyleSheet) {
	sheet.Media("(max-width: " + "600px" + ")", func(*StyleSheet){})
}
`})
	if got := rules(ds)[contracts.RuleRawMediaWidth]; got != 3 {
		t.Fatalf("want raw width diagnostics for literal, dynamic and builder concatenations, got %d: %+v", got, ds)
	}
}

func TestKitMediaWidthInSprintf(t *testing.T) {
	const kit = "framework/ui/probe.go"
	ds := fixture(t, map[string]string{kit: `package ui
import format "fmt"
func widthCSS(width string, n int) string {
	return format.Sprintf("@media (min-width: %s) { .probe {} }", width) +
		format.Sprintf("@media (width < %[1]dpx) { .probe {} }", n) +
		format.Sprintf("@container (width < %s) { .probe {} }", width) +
		format.Sprintf("@media (hover: hover) { .probe { opacity: %d%% } }", n)
}
`})
	if got := rules(ds)[contracts.RuleRawMediaWidth]; got != 2 {
		t.Fatalf("want two raw width diagnostics in format strings, got %d: %+v", got, ds)
	}
}
