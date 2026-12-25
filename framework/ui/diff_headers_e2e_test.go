package ui_test

import (
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestDiffHeadersStayOutsideHunks(t *testing.T) {
	t.Parallel()
	patch := "--- a/first.sql\n+++ b/first.sql\n@@ -1,2 +1,2 @@\n--- SQL comment\n---- separator\n+++ increment\n++++ expression\n--- a/second.txt\n+++ b/second.txt\n@@ -1 +1 @@\n--- another removal\n+++ another addition"
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		t.Run(string(mode), func(t *testing.T) {
			server := themeTestPageWithHead(t, "", string(ui.DiffViewer(ui.DiffViewerConfig{Patch: patch, Mode: mode})))
			ctx := moduleTestCtxURL(t, server.URL)
			var files int
			var code []string
			chromedptest.MustDo(t, ctx,
				chromedptest.EvalInto(`document.querySelectorAll('.fui-diff-viewer__file').length`, &files),
				chromedptest.EvalInto(`[...document.querySelectorAll('.fui-diff-viewer__code')].map(node => node.textContent)`, &code),
			)
			if files != 4 || len(code) != 6 {
				t.Fatalf("file rows = %d, code rows = %q; want four headers and six changed lines", files, code)
			}
			for _, want := range []string{"-- SQL comment", "--- separator", "++ increment", "+++ expression", "-- another removal", "++ another addition"} {
				if !slices.Contains(code, want) {
					t.Errorf("missing changed code %q", want)
				}
			}
		})
	}
}
