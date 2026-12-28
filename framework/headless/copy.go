package headless

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Copy-specific parts rendered when CSSStateLabels is enabled.
const (
	PartCopyCopied Part = "copy-copied"
	PartCopyFailed Part = "copy-failed"
)

// CopyToast configures an optional toast fired after a successful copy.
type CopyToast struct {
	Title   string // defaults to Strings.CopyCopied
	Body    string
	Variant string // "success" (default), "info", "warning" or "danger"
	TTLMS   int    // defaults to 3000
}

// CopyButtonProps configures a clipboard copy control backed by headless-copy.
type CopyButtonProps struct {
	// Target is the id of the element whose text is copied; a leading "#" is dropped. Required.
	Target string
	// Label is the visible text before copying. Defaults to Strings.CopyLabel ("Copy").
	Label string
	// CopiedLabel is shown briefly after success. Defaults to Strings.CopyCopied ("Copied").
	CopiedLabel string
	// FailedLabel is shown when the clipboard refuses the copy. Defaults to Strings.CopyNotCopied ("Not copied").
	FailedLabel string
	// AnnounceText is spoken in the polite status region on success. Defaults to Strings.CopyCopied.
	AnnounceText string
	// FailedAnnounceText is spoken when the clipboard refuses the copy. Defaults to Strings.CopyFailed.
	FailedAnnounceText string
	// IconOnly hides the visible label and keeps an accessible name (default Strings.CopyToClipboard).
	IconOnly bool
	// Icon is an optional aria-hidden glyph rendered inside the button.
	Icon render.HTML
	// AriaLabel overrides the accessible name on the button.
	AriaLabel string
	// Title sets an optional title attribute on the button.
	Title string
	// Toast, when non-nil, fires a toast via headless-feedback after a successful copy.
	Toast *CopyToast
	// CSSStateLabels renders separate PartCopyCopied / PartCopyFailed spans for CSS-driven
	// state swapping (used by framework/ui.CopyButton). When false, headless-copy swaps the
	// label text directly inside the PartLabel span so unstyled markup works with zero CSS.
	CSSStateLabels bool
	// ID lands on the <button>, not the wrapper.
	ID         string
	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings // nil means the English defaults
}

// CopyButton renders a clipboard copy control wired to headless-copy.
func CopyButton(p CopyButtonProps, s Classes) render.HTML {
	ensureCopyBehavior()
	targetID := cleanCopyTarget(p.Target)
	w := p.Strings.readOnly()
	label := fallbackString(p.Label, w.CopyLabel)
	copied := fallbackString(p.CopiedLabel, w.CopyCopied)
	failedLabel := fallbackString(p.FailedLabel, w.CopyNotCopied)
	announce := fallbackString(p.AnnounceText, w.CopyCopied)
	failedAnnounce := fallbackString(p.FailedAnnounceText, w.CopyFailed)

	b := p.Parts.Box(s)
	btnOwned := p.Icon == "" || ownedSlot(p.Icon)
	btnAttrs := internalIf(btnOwned, Attrs(map[string]string{
		"type":       "button",
		"id":         p.ID,
		"title":      p.Title,
		"aria-label": copyAriaLabel(p, w),
	}))
	if toastJSON := encodeCopyToast(p.Toast, w); toastJSON != "" {
		btnAttrs["data-hui-copy-toast"] = toastJSON
	}

	btn := b.El("button", PartControl, btnAttrs, copyButtonInner(b, p, btnOwned, label, copied, failedLabel)...)
	status := b.El("span", PartStatus, Internal(Mark(Attrs(map[string]string{
		"role":      "status",
		"aria-live": "polite",
	}), "data-hui-copy-status")))

	wrapAttrs := Merge(Safe(p.ExtraAttrs), Mark(Attrs(map[string]string{
		"data-hui-copy-target":   targetID,
		"data-hui-copy-name":     targetID,
		"data-hui-copy-copied":   copied,
		"data-hui-copy-back":     label,
		"data-hui-copy-sentence": announce,
		"data-hui-copy-failed":   failedAnnounce,
	}), "data-hui-copy"))
	if !p.CSSStateLabels && !p.IconOnly {
		wrapAttrs["data-hui-copy-failed-label"] = failedLabel
	}
	return b.El("span", PartRoot, wrapAttrs, btn, status)
}

func cleanCopyTarget(raw string) string {
	if raw == "" {
		panic("headless: CopyButton requires Target")
	}
	targetID := strings.TrimPrefix(raw, "#")
	if targetID == "" || strings.ContainsAny(targetID, " \t\n\r\f.>[:#") {
		panic("headless: CopyButton Target must be an element id (a leading # is allowed), not a CSS selector: " +
			strconv.Quote(raw))
	}
	return targetID
}

func fallbackString(value, def string) string {
	if value != "" {
		return value
	}
	return def
}

func copyAriaLabel(p CopyButtonProps, w *Strings) string {
	if p.AriaLabel != "" {
		return p.AriaLabel
	}
	if p.IconOnly {
		return w.CopyToClipboard
	}
	return ""
}

func encodeCopyToast(t *CopyToast, w *Strings) string {
	if t == nil {
		return ""
	}
	variant := fallbackString(t.Variant, "success")
	title := fallbackString(t.Title, w.CopyCopied)
	ttl := t.TTLMS
	if ttl <= 0 {
		ttl = 3000
	}
	cfg := map[string]any{
		"variant": variant,
		"title":   title,
		"ttl":     ttl,
	}
	if t.Body != "" {
		cfg["body"] = t.Body
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	return string(b)
}

func copyButtonInner(b Box, p CopyButtonProps, btnOwned bool, label, copied, failedLabel string) []render.HTML {
	if p.IconOnly {
		glyph := p.Icon
		if glyph == "" {
			glyph = render.Text("⧉")
		}
		return []render.HTML{b.El("span", PartIcon, Attrs(map[string]string{"aria-hidden": "true"}), glyph)}
	}
	var inner []render.HTML
	if p.Icon != "" {
		inner = append(inner, b.El("span", PartIcon, Attrs(map[string]string{"aria-hidden": "true"}), p.Icon))
	}
	if p.CSSStateLabels {
		return append(inner,
			b.El("span", PartLabel, internalIf(!btnOwned, nil), render.Text(label)),
			b.El("span", PartCopyCopied, internalIf(!btnOwned, Attrs(map[string]string{"aria-hidden": "true"})), render.Text(copied)),
			b.El("span", PartCopyFailed, internalIf(!btnOwned, Attrs(map[string]string{"aria-hidden": "true"})), render.Text(failedLabel)),
		)
	}
	return append(inner, b.El("span", PartLabel, internalIf(!btnOwned, Mark(nil, "data-hui-copy-label")), render.Text(label)))
}

func registerSpec_copy_1() {
	registerBuiltin(Spec{
		Name:    "CopyButton",
		Anatomy: []Part{PartRoot, PartControl, PartIcon, PartLabel, PartCopyCopied, PartCopyFailed, PartStatus},
		Hooks: []string{
			"data-hui-copy",
			"data-hui-copy-target",
			"data-hui-copy-name",
			"data-hui-copy-copied",
			"data-hui-copy-back",
			"data-hui-copy-sentence",
			"data-hui-copy-failed",
			"data-hui-copy-failed-label",
			"data-hui-copy-label",
			"data-hui-copy-status",
			"data-hui-copy-toast",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return CopyButton(CopyButtonProps{Target: "cmd", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "default",
				Why:  "unstyled copy control swaps its label in place via headless-copy so it works with zero CSS and announces success or clipboard refusal politely",
				HTML: CopyButton(CopyButtonProps{Target: "install-cmd"}, s),
			}, {
				Name: "css-state-labels",
				Why:  "design systems can opt into separate copied and failed spans swapped by CSS on the copy state attribute while keeping the original label as the accessible name",
				HTML: CopyButton(CopyButtonProps{Target: "install-cmd", CSSStateLabels: true, Icon: SpecimenGlyph}, s),
			}, {
				Name: "icon-only",
				Why:  "an icon-only copy control omits visible text and supplies a localized aria-label so keyboard and screen-reader users still know what it copies",
				HTML: CopyButton(CopyButtonProps{Target: "api-token", IconOnly: true, Icon: SpecimenGlyph}, s),
			}, {
				Name: "with-toast",
				Why:  "attaching CopyToast fires a confirmation toast through headless-feedback only after navigator.clipboard.writeText resolves",
				HTML: CopyButton(CopyButtonProps{Target: "install-cmd", Toast: &CopyToast{Body: "go run ./cmd/gofastr dev"}}, s),
			}}
		},
	})
}
