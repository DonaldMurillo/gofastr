package runtime

import (
	"strings"
	"testing"
)

// TestRuntimeModule_FormErrors pins the failure module's shape: the
// marker-less demand module rpc.js loads on a refused form submission,
// the headless hooks it places the envelope through (never a kit
// class: the kit renames its classes without the kernel noticing),
// the toast fallback, and the IIFE structure the other demand modules
// carry.
func TestRuntimeModule_FormErrors(t *testing.T) {
	src, ok := Module("formerrors")
	if !ok {
		t.Fatal("formerrors module not embedded")
	}
	for _, want := range []string{
		`[data-hui-field]`,       // the field group headless.Field renders
		`[data-hui-choice]`,      // a standalone choice's root
		`[data-hui-field-error]`, // the error node: rendered, reserved or live
		`"live"`,                 // the module's own nodes, told apart for clear()
		`'filled'`,               // a rendered node the module wrote into
		"aria-invalid",
		"aria-describedby",
		"cui-form-errors", // the one polite region every refusal is read from
		"'polite'",
		"_toastOrFallback",
		"NS._formErrors",
		"loadedModules",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("formerrors module missing %q", want)
		}
	}
	if strings.Contains(src, "'alert'") {
		t.Error("formerrors must not make each error its own alert: a refusal is read once, from the polite region")
	}
	if strings.Contains(src, "innerHTML") {
		t.Error("formerrors must build its markup with DOM calls, never innerHTML")
	}
	if strings.Contains(src, "fui-") {
		t.Error("formerrors names a kit class: the kernel places errors by headless hook only")
	}
	// 4000 → 4400 (#704): the one polite region, an id for every live
	// node, a radio named by its group's legend, and the region emptied
	// on navigation. 4400 → 4540: a refusal that names no field stays as
	// the form's last line (TestRefusalNamingNoFieldStaysInTheForm).
	// 4540 → 5040: that line is toasted only when it is out of sight, and a
	// changed field loses its error (TestAChangedFieldLosesItsRefusal).
	// 5040 → 5180: a line just out of sight is scrolled to, where the toast
	// used to cover the button the reader presses again.
	// 5180 → 5240: a refusal takes an earlier "Saved" notice away
	// (TestARefusalTakesTheSavedNoticeAway).
	// 5240 → 5290: a field the browser or its own check still refuses stays
	// marked as the reader types (TestAChangedFieldKeepsAnotherChecksMark).
	// 5290 → 5330: a file field's own refusal stays when the pick that
	// caused it changes the field (TestE2E_EveryRefusedFileHoldsTheForm).
	if size := ModuleSize("formerrors"); size > 5330 {
		t.Errorf("formerrors module is %d bytes, budget is 5330", size)
	}
	trimmed := strings.TrimSpace(src)
	if !strings.HasPrefix(trimmed, "(()=>{'use strict'") && !strings.HasPrefix(trimmed, "(() => {") {
		t.Errorf("formerrors module should be an arrow IIFE, got %q", truncate(trimmed, 40))
	}
	if !strings.HasSuffix(trimmed, "})();") {
		t.Error("formerrors module should end with })();")
	}
	// rpc.js only delegates: the rendering lives here.
	rpc, _ := Module("rpc")
	if !strings.Contains(rpc, "loadModule('formerrors')") && !strings.Contains(rpc, `loadModule("formerrors")`) {
		t.Error("rpc.js must demand-load formerrors on a refused form submission")
	}
	if strings.Contains(rpc, "data-hui-field-error") {
		t.Error("rpc.js must not render form errors itself; that is the formerrors module's job")
	}
}
