package ui_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A file refused as it is chosen reads as an error in both file fields, and a reset takes the pictures away.
func TestFileFieldsStyleALiveRefusal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	body := `<form id="f">` + string(ui.FileDropzone(ui.FileDropzoneConfig{Name: "drop", Label: "Files", MaxSizeMB: 1, ShowPreview: true})) +
		string(ui.FileUpload(ui.FileUploadConfig{Name: "upload", ID: "upload", Label: "File", MaxSizeMB: 1})) + `</form><span id="danger" style="color: var(--color-danger)"></span>`
	srv := themeTestPageWithHead(t, "<style>"+th.CSSCustomProperties()+"\n"+css.String()+"</style>", body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(800, 600))
	// The nodes the upload module writes, in the place it writes them.
	var got string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`['drop', 'upload'].map((id) => {
		const p = document.createElement('p');
		p.setAttribute('data-hui-field-error', 'live');
		p.textContent = 'Too large';
		document.getElementById(id).closest('[data-hui-field]').append(p);
		const cs = getComputedStyle(p);
		return [cs.color === getComputedStyle(document.getElementById('danger')).color, cs.fontSize, cs.marginTop].join(' ');
	}).join(', ')`, &got))
	if want := "true 14px 0px, true 14px 0px"; got != want {
		t.Errorf("[danger, size, margin] of the dropzone's and the upload's error: %s, want %s", got, want)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.filedropzone`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`{ const dt = new DataTransfer(), input = document.getElementById('drop'); dt.items.add(new File(['x'], 'a.png', {type: 'image/png'})); input.files = dt.files; input.dispatchEvent(new Event('change', {bubbles: true})); }`),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.fui-drop__preview').length === 1`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').reset()`),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.fui-drop__preview').length === 0`, chromedp.WithPollingTimeout(5*time.Second)))
}
