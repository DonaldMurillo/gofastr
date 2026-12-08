package print

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestPrintPreservesDataTableCellStyles(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	amount := ui.DataTable(ui.DataTableConfig{
		Columns: []ui.Column{{Key: "amount", Header: "Amount", Align: "end"}},
		Rows: []ui.Row{
			{Cells: map[string]render.HTML{"amount": render.Text("$24.00")}},
			{Cells: map[string]render.HTML{"amount": render.Text("$18.00")}},
		},
	})
	body := string(amount) + `<table id="plain"><tbody><tr><td>Summary</td></tr></tbody></table>`
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/app.css"}).Document(Document{Name: "doc", Path: "/doc", Build: docBuild(body)})
	mux := http.NewServeMux()
	mux.HandleFunc("/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, `:root {color-scheme: light dark;} body {font-size: 20px; line-height: 2;}`)
	})
	mux.Handle("/", mount(t, b))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t)
	var got struct {
		DataAlign, PlainAlign, DataPadding, PlainPadding string
		Scheme, FontSize                                 string
	}
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: "print"}),
		chromedp.Navigate(srv.URL+"/print/doc"), chromedptest.EvalInto(`(() => {
			const data = getComputedStyle(document.querySelector('.fui-data-table__table tbody td'));
			const plain = getComputedStyle(document.querySelector('#plain td'));
			return {DataAlign: data.textAlign, PlainAlign: plain.textAlign,
				DataPadding: data.paddingInlineStart, PlainPadding: plain.paddingInlineStart,
				Scheme: getComputedStyle(document.documentElement).colorScheme,
				FontSize: getComputedStyle(document.body).fontSize};
		})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.DataAlign != "end" || got.PlainAlign != "start" || got.DataPadding != "16px" || got.PlainPadding != "8px" {
		t.Errorf("printed table cell styles = %+v, want DataTable end/16px and plain start/8px", got)
	}
	if got.Scheme != "light" || got.FontSize != "16px" {
		t.Errorf("print shell color scheme and font size = %s, %s, want light and 12pt", got.Scheme, got.FontSize)
	}
}
