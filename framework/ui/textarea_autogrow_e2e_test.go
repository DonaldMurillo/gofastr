package ui_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// A pasted log scrolls inside its box, so the button after it stays in reach. A few lines still show
// whole, with nothing to scroll.
func TestAutogrowStopsAtMostOfTheScreen(t *testing.T) {
	t.Parallel()
	box := func(id string, lines int) string {
		return string(ui.TextArea(ui.TextAreaConfig{Name: id, Label: id, ID: id, Autogrow: true, Value: strings.Repeat("a line of the log\n", lines)}))
	}
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	ctx := moduleTestCtxURL(t, themeTestPageWithHead(t, kitSheets(), box("short", 6)+box("long", 400)).URL)
	if !pollJS(ctx, moduleLoaded("textarea")) {
		t.Fatal("the textarea module never loaded")
	}
	state := `(function(){var s=document.getElementById('short'),l=document.getElementById('long');` +
		`return [s.scrollHeight<=s.clientHeight, s.clientHeight>100, l.scrollHeight>l.clientHeight, l.offsetHeight<=Math.ceil(innerHeight*0.6)].join();})()`
	if !pollJS(ctx, state+`==='true,true,true,true'`) {
		t.Errorf("[short shows whole, has grown, long scrolls, stops at 60vh] = %s", evalString(ctx, state))
	}
}

// The list names the chosen files; the sentence that repeats them is for a screen reader.
func TestUploadStatusIsOutOfSight(t *testing.T) {
	t.Parallel()
	body := string(ui.FileUpload(ui.FileUploadConfig{Name: "one", Label: "One"})) + string(ui.FileDropzone(ui.FileDropzoneConfig{Name: "two", Label: "Two"}))
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	ctx := moduleTestCtxURL(t, themeTestPageWithHead(t, kitSheets(), body).URL)
	state := `(function(){return [...document.querySelectorAll('[data-hui-drop-status]')].map(function(s){s.textContent='1 file chosen: plan.pdf';` +
		`return s.offsetWidth+'x'+s.offsetHeight+getComputedStyle(s).display;}).join();})()`
	if !pollJS(ctx, state+`==='1x1block,1x1block'`) {
		t.Errorf("the status sentences measure %s, want one hidden pixel each that is still read", evalString(ctx, state))
	}
}
