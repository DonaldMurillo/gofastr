package style

import (
	"strings"
	"testing"
)

func TestOverlayPrimitivesMixInOklabAndExposeBackdropBlur(t *testing.T) {
	css := OverlayBackdropCSS("  ")
	for _, want := range []string{
		"color-mix(in oklab,",
		"-webkit-backdrop-filter: blur(",
		"backdrop-filter: blur(",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("OverlayBackdropCSS missing %q:\n%s", want, css)
		}
	}
	if strings.Contains(css, "in srgb") {
		t.Errorf("OverlayBackdropCSS must not mix in srgb:\n%s", css)
	}
}

func TestOverlayEdgeDrawerDirectionsAndGuard(t *testing.T) {
	endCSS := OverlayEdgeDrawerCSS("  ", "end", "")
	for _, want := range []string{
		"border-inline-start:",
		"border-start-start-radius:",
		"border-end-start-radius:",
		"overscroll-behavior: contain;",
	} {
		if !strings.Contains(endCSS, want) {
			t.Errorf("end drawer CSS missing %q:\n%s", want, endCSS)
		}
	}

	startCSS := OverlayEdgeDrawerCSS("  ", "start", "min(85vw, 360px)")
	for _, want := range []string{
		"inline-size: min(85vw, 360px);",
		"border-inline-end:",
		"border-start-end-radius:",
		"border-end-end-radius:",
	} {
		if !strings.Contains(startCSS, want) {
			t.Errorf("start drawer CSS missing %q:\n%s", want, startCSS)
		}
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("OverlayEdgeDrawerProps with invalid edge should panic")
		}
	}()
	_ = OverlayEdgeDrawerProps("top", "")
}

func TestOverlayBottomSheetCSS(t *testing.T) {
	css := OverlayBottomSheetCSS("  ", "75dvh")
	for _, want := range []string{
		"border-block-start:",
		"border-start-start-radius:",
		"border-start-end-radius:",
		"max-block-size: 75dvh;",
		"overscroll-behavior: contain;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("bottom sheet CSS missing %q:\n%s", want, css)
		}
	}
}
