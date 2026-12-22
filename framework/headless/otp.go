package headless

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// OneTimeCode parts. The canonical submitted text input is PartControl.
const (
	PartOneTimeCodeCells     Part = "onetimecode-cells"
	PartOneTimeCodeCell      Part = "onetimecode-cell"
	PartOneTimeCodeSeparator Part = "onetimecode-separator"
)

// OneTimeCodeProps configures a segmented one-time code control paired with a
// canonical single text input for no-JS submission and native form validation.
type OneTimeCodeProps struct {
	// Name is the form-field name the canonical input submits under. Required.
	Name string
	// Digits is how many digits the code has. Default 6.
	Digits int
	// GroupSize inserts a visual separator after every GroupSize cells (for
	// example 3 for "123 – 456" or 4 for "1234 – 5678"). Zero renders a flat row.
	GroupSize int
	// Value is an optional initial code value (only ASCII digits are kept).
	Value string
	// Placeholder hints the expected code on the canonical input (e.g. "000000").
	// If it is a single rune or consists of Digits ASCII digits, each cell also
	// receives its matching rune as a placeholder.
	Placeholder string
	// EnterKeyHint labels the on-screen keyboard's enter key on the canonical
	// input and the final cell. Default "done".
	EnterKeyHint string
	Required     bool
	Disabled     bool
	Invalid      bool
	// Autofocus puts the cursor in the first cell when the page opens, after a
	// client navigation too. It takes focus from nothing the reader is using.
	Autofocus bool

	// ID and Extra land on the canonical input so a host Field's <label for>
	// points directly at the submitted control.
	ID          string
	DescribedBy string
	Extra       html.Attrs

	Parts Parts
	// Strings are the words it says; nil means the English defaults.
	Strings *Strings
}

// OneTimeCode renders a segmented per-digit input group backed by a canonical
// text input carrying name, pattern, minlength, maxlength, and
// autocomplete="one-time-code". With JavaScript enabled, headless-otp wires
// the separate tabbable, pasteable digit cells to the canonical input; without
// JavaScript, the canonical input submits the code directly. The bound digit
// group takes its name from that input's label, falling back to OneTimeCodeGroup.
func OneTimeCode(p OneTimeCodeProps, s Classes) render.HTML {
	digits, enter := validateOTPProps(p)
	w := p.Strings.Resolve()
	b := p.Parts.Box(s)

	val := cleanOTPDigits(p.Value, digits)
	placeholder := scrubControlBytes(p.Placeholder)
	digitLen := strconv.Itoa(digits)

	cellsAttrs := Attrs(map[string]string{
		"role":       "group",
		"aria-label": w.OneTimeCodeGroup,
	})
	Mark(cellsAttrs, "data-hui-otp-cells")

	rootAttrs := html.Attrs{}
	Mark(rootAttrs, "data-hui-otp")
	if p.Invalid {
		Mark(rootAttrs, "data-invalid")
	}

	return b.El("div", PartRoot, rootAttrs,
		b.El("div", PartOneTimeCodeCells, Internal(cellsAttrs), otpCells(b, p, w, digits, digitLen, enter, val, placeholder)...),
		b.El("input", PartControl, Internal(otpCanonicalInput(p, digitLen, enter, val, placeholder))),
	)
}

func validateOTPProps(p OneTimeCodeProps) (digits int, enter string) {
	if p.Name == "" {
		panic("headless: OneTimeCode requires Name — a control with no name submits nothing")
	}
	if p.Digits < 0 {
		panic("headless: OneTimeCode Digits " + strconv.Itoa(p.Digits) + " is negative")
	}
	if p.GroupSize < 0 {
		panic("headless: OneTimeCode GroupSize " + strconv.Itoa(p.GroupSize) + " is negative")
	}
	digits = p.Digits
	if digits == 0 {
		digits = 6
	}
	enter = p.EnterKeyHint
	if enter == "" {
		enter = "done"
	}
	return digits, enter
}

func otpCells(b Box, p OneTimeCodeProps, w *Strings, digits int, digitLen, enter, val, placeholder string) []render.HTML {
	valRunes := []rune(val)
	phRunes := []rune(placeholder)
	cells := make([]render.HTML, 0, digits+digits/2)
	for i := range digits {
		if p.GroupSize > 0 && i > 0 && i%p.GroupSize == 0 {
			sepAttrs := Attrs(map[string]string{"aria-hidden": "true"})
			cells = append(cells, b.El("span", PartOneTimeCodeSeparator, Internal(sepAttrs), render.Text("–")))
		}
		cells = append(cells, b.El("input", PartOneTimeCodeCell, Internal(otpCellAttrs(p, w, i, digits, digitLen, enter, valRunes, phRunes))))
	}
	return cells
}

func otpCellAttrs(p OneTimeCodeProps, w *Strings, i, digits int, digitLen, enter string, valRunes, phRunes []rune) html.Attrs {
	cellMax, cellAC := "1", "off"
	if i == 0 {
		cellMax, cellAC = digitLen, "one-time-code"
	}
	cellEnter := "next"
	if i == digits-1 {
		cellEnter = enter
	}
	cellAttrs := html.Attrs{
		"type":              "text",
		"inputmode":         "numeric",
		"autocomplete":      cellAC,
		"maxlength":         cellMax,
		"spellcheck":        "false",
		"autocapitalize":    "off",
		"enterkeyhint":      cellEnter,
		"aria-label":        w.fill(w.OneTimeCodeDigit, "n", i+1, "total", digits),
		"data-hui-otp-cell": strconv.Itoa(i),
	}
	if i < len(valRunes) {
		cellAttrs["value"] = string(valRunes[i])
	}
	if ph := otpCellPlaceholder(phRunes, i, digits); ph != "" {
		cellAttrs["placeholder"] = ph
	}
	attrsSet(cellAttrs, "aria-describedby", p.DescribedBy)
	Flag(cellAttrs, "disabled", p.Disabled)
	if p.Invalid {
		cellAttrs["aria-invalid"] = "true"
	}
	return cellAttrs
}

func otpCanonicalInput(p OneTimeCodeProps, digitLen, enter, val, placeholder string) html.Attrs {
	input := Merge(Safe(p.Extra,
		"type", "name", "value", "autocomplete", "inputmode", "pattern",
		"minlength", "maxlength", "spellcheck", "autocapitalize", "enterkeyhint",
		"required", "disabled", "aria-invalid", "aria-describedby", "placeholder",
	), html.Attrs{
		"type":           "text",
		"name":           p.Name,
		"autocomplete":   "one-time-code",
		"inputmode":      "numeric",
		"pattern":        "[0-9]{" + digitLen + "}",
		"minlength":      digitLen,
		"maxlength":      digitLen,
		"spellcheck":     "false",
		"autocapitalize": "off",
		"enterkeyhint":   enter,
	})
	Mark(input, "data-hui-otp-input")
	attrsSet(input, "value", val)
	attrsSet(input, "placeholder", placeholder)
	attrsSet(input, "id", p.ID)
	attrsSet(input, "aria-describedby", p.DescribedBy)
	Flag(input, "required", p.Required)
	Flag(input, "disabled", p.Disabled)
	Flag(input, "autofocus", p.Autofocus)
	if p.Invalid {
		input["aria-invalid"] = "true"
	}
	return input
}

func cleanOTPDigits(raw string, limit int) string {
	if raw == "" || limit <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), limit))
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
			if b.Len() >= limit {
				break
			}
		}
	}
	return b.String()
}

func otpCellPlaceholder(runes []rune, index, digits int) string {
	if len(runes) == 0 {
		return ""
	}
	if len(runes) == 1 {
		if unicode.IsControl(runes[0]) {
			return ""
		}
		return string(runes[0])
	}
	if len(runes) == digits {
		for _, r := range runes {
			if r < '0' || r > '9' {
				return ""
			}
		}
		return string(runes[index])
	}
	return ""
}

func init() {
	Register(Spec{
		Name:    "OneTimeCode",
		Anatomy: []Part{PartRoot, PartOneTimeCodeCells, PartOneTimeCodeCell, PartOneTimeCodeSeparator, PartControl},
		Hooks: []string{
			"data-hui-otp",
			"data-hui-otp-cells",
			"data-hui-otp-cell",
			"data-hui-otp-input",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return OneTimeCode(OneTimeCodeProps{
				Name:      "code",
				ID:        "otp",
				Digits:    6,
				GroupSize: 3,
				Parts:     parts,
			}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "six digits",
				Why:  "renders six separate tabbable, pasteable digit cells backed by one canonical text input carrying name, pattern, minlength, maxlength, and autocomplete=one-time-code so progressive enhancement and no-JS submission share one contract",
				HTML: Field(FieldProps{Label: "Authentication code", For: "otp-code", Required: true}, k.For("Field"),
					func(c FieldControl) render.HTML {
						return OneTimeCode(OneTimeCodeProps{
							Name:        "code",
							ID:          c.ID,
							Required:    c.Required,
							Invalid:     c.Invalid,
							DescribedBy: c.DescribedBy,
							Placeholder: "042819",
						}, s)
					}),
			}, {
				Name: "grouped eight digits",
				Why:  "GroupSize inserts aria-hidden visual separators between digit groups without altering the submitted single field value",
				HTML: Field(FieldProps{Label: "Recovery code", For: "otp-recovery"}, k.For("Field"),
					func(c FieldControl) render.HTML {
						return OneTimeCode(OneTimeCodeProps{
							Name:        "recovery_code",
							ID:          c.ID,
							Digits:      8,
							GroupSize:   4,
							DescribedBy: c.DescribedBy,
						}, s)
					}),
			}}
		},
	})
}
