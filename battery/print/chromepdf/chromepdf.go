// Package chromepdf is the headless-Chromium PDFRenderer for battery/print.
package chromepdf

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/print"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Options configures the headless-Chromium PDF renderer.
type Options struct {
	// ExecPath is the path to the Chromium/Chrome binary.
	ExecPath string

	// Timeout bounds one render, Chrome's start included; default 30s.
	Timeout time.Duration

	// ExtraFlags are Chromium flags as "name" or "name=value".
	ExtraFlags []string

	// Scale is the print scale (1 = 100%).
	Scale float64

	// AllowedHosts names the hosts the print document may fetch subresources
	// from; empty means no network. It does not widen the document's CSP:
	// images and fonts stay blocked, only the BaseURL stylesheet is fetched.
	AllowedHosts []string
}

type renderer struct{ opts Options }

// New returns a print.PDFRenderer backed by headless Chromium.
func New(o Options) print.PDFRenderer {
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Second
	}
	if o.Scale <= 0 {
		o.Scale = 1
	}
	return &renderer{opts: o}
}

// RenderPDF implements print.PDFRenderer.
func (rd *renderer) RenderPDF(ctx context.Context, html string, p print.PageConfig, _ string) ([]byte, error) {
	allocOpts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	allocOpts = append(allocOpts, chromedp.WSURLReadTimeout(rd.opts.Timeout), chromedp.StartTimeout(rd.opts.Timeout))
	if rd.opts.ExecPath != "" {
		allocOpts = append(allocOpts, chromedp.ExecPath(rd.opts.ExecPath))
	}
	allocOpts = append(allocOpts, chromedp.Flag("host-resolver-rules", hostResolverRules(rd.opts.AllowedHosts)))
	for _, f := range rd.opts.ExtraFlags {
		name, val := parseFlag(f)
		allocOpts = append(allocOpts, chromedp.Flag(name, val))
	}

	ctx, cancel := context.WithTimeout(ctx, rd.opts.Timeout)
	defer cancel()
	actx, acancel := chromedp.NewExecAllocator(ctx, allocOpts...)
	defer acancel()
	bctx, bcancel := chromedp.NewContext(actx)
	defer bcancel()

	w, h := paperInches(p)

	var pdf []byte
	err := chromedp.Do(bctx,
		chromedp.Navigate("about:blank"),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return setContentAndWaitLoad(ctx, html)
		}),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			res, err := cdp.Call(ctx, t, page.PrintToPDF, page.PrintToPDFParams{
				PrintBackground:   new(true),
				PreferCSSPageSize: new(true),
				PaperWidth:        w,
				PaperHeight:       h,
				MarginTop:         new(0.0),
				MarginRight:       new(0.0),
				MarginBottom:      new(0.0),
				MarginLeft:        new(0.0),
				Scale:             rd.opts.Scale,
				GenerateTaggedPDF: new(false),
			})
			pdf = res.Data
			return err
		}),
	)
	if err != nil {
		return nil, err
	}
	return pdf, nil
}

func setContentAndWaitLoad(ctx context.Context, html string) error {
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return err
	}
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	loaded := make(chan struct{})
	var once sync.Once
	if err := chromedp.Listen(lctx, func(ev any) {
		if _, ok := ev.(*page.EventLoadEventFired); ok {
			once.Do(func() { close(loaded) })
		}
	}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, page.SetDocumentContent, page.SetDocumentContentParams{FrameID: tree.FrameTree.Frame.ID, HTML: html}); err != nil {
		return err
	}
	select {
	case <-loaded:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func parseFlag(f string) (string, any) {
	f = strings.TrimPrefix(f, "--")
	if i := strings.IndexByte(f, '='); i >= 0 {
		return f[:i], f[i+1:]
	}
	return f, true
}

func paperInches(p print.PageConfig) (float64, float64) {
	var w, h float64
	switch p.Size {
	case print.Letter:
		w, h = 8.5, 11
	case print.Legal:
		w, h = 8.5, 14
	default:
		w, h = 8.27, 11.69
	}
	if p.Orientation == print.Landscape {
		w, h = h, w
	}
	return w, h
}

func hostResolverRules(allowed []string) string {
	rules := []string{"MAP * ~NOTFOUND"}
	for _, h := range allowed {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		rules = append(rules, "EXCLUDE "+h)
	}
	return strings.Join(rules, ",")
}
