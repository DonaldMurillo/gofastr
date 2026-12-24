package auditcmd

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/chromedp/chromedp"
)

const duplicateSkipLinkID = "duplicate-skip-link"

const extraSkipLinksJS = `(() => {
	const own = document.querySelector('a[data-skip-link]');
	const hash = (own && own.hash) || '#main-content';
	let id = hash.slice(1);
	try { id = decodeURIComponent(id); } catch (_) {}
	const target = document.getElementById(id);
	if (!target) return JSON.stringify({own: !!own, extra: []});
	const page = (u) => u.origin + u.pathname + u.search;
	const links = [...document.querySelectorAll('a[href]')].filter((a) =>
		a.hash === hash && page(a) === page(location)
		&& !a.hasAttribute('data-hui-back-to-top')
		&& a.tabIndex >= 0 && !a.closest('[inert]') && a.checkVisibility({visibilityProperty: true})
		&& a.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING);
	const keep = links.includes(own) ? own : links[0];
	const name = (a) => 'a' + (a.id ? '#' + CSS.escape(a.id) : [...a.classList].map((c) => '.' + CSS.escape(c)).join(''))
		+ '[href="' + a.getAttribute('href') + '"] "' + a.textContent.trim() + '"';
	return JSON.stringify({own: !!own, extra: links.filter((a) => a !== keep).map((a) => ({html: a.outerHTML, target: [name(a)]}))});
})()`

func duplicateSkipLinks(ctx context.Context, scheme string) ([]axetest.Violation, error) {
	raw, err := chromedp.Run(ctx, chromedp.Evaluate[string](extraSkipLinksJS))
	if err != nil {
		return nil, fmt.Errorf("skip link check: %w", err)
	}
	var found struct {
		Own   bool                   `json:"own"`
		Extra []axetest.ViolatedNode `json:"extra"`
	}
	if err := json.Unmarshal([]byte(raw), &found); err != nil {
		return nil, fmt.Errorf("skip link check: %w", err)
	}
	if len(found.Extra) == 0 {
		return nil, nil
	}
	help := "More than one skip link leads to the main content; keep the first"
	if found.Own {
		help = "GoFastr already starts the page with a skip link; remove this one, and change the words with App.WithSkipLabel"
	}
	return []axetest.Violation{{
		ID:      duplicateSkipLinkID,
		Impact:  "moderate",
		Help:    help,
		HelpURL: "https://gofastr.dev/docs/accessibility",
		Nodes:   found.Extra,
		Scheme:  scheme,
	}}, nil
}
