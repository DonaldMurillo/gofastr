package ui

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// VariantCSS is a registered variant's look as property, value pairs;
// "{colors.primary}" resolves to var(--color-primary).
type VariantCSS struct {
	// Props is the base state. Required.
	Props []string
	// Hover is emitted under :hover.
	Hover []string
	// Focus is emitted under :focus-visible.
	Focus []string
}

// StatusVariantCSS is a registered status variant's accent colour and icon.
type StatusVariantCSS struct {
	// Color is the accent. Required.
	Color string
	// Icon is Callout's and Notification's glyph, "•" when empty; no `"`, `\` or newline.
	Icon string
}

// RegisterButtonVariant registers a ButtonVariant for every button-classed
// component. Call it at init; it panics on an invalid, reserved or taken name,
// empty or odd Props, Hover or Focus, or after the ui-button sheet was built.
func RegisterButtonVariant(name string, css VariantCSS) ButtonVariant {
	buttonMods.register("RegisterButtonVariant", name, kindVariant, css)
	buttonClasses.get()[headless.Part("root--"+name)] = "fui-button--" + name
	return ButtonVariant(name)
}

// RegisterButtonSize is RegisterButtonVariant for a ButtonSize.
func RegisterButtonSize(name string, css VariantCSS) ButtonSize {
	buttonMods.register("RegisterButtonSize", name, kindSize, css)
	buttonClasses.get()[headless.Part("root--"+name)] = "fui-button--" + name
	return ButtonSize(name)
}

// RegisterCardVariant registers a CardVariant, with RegisterButtonVariant's panics.
func RegisterCardVariant(name string, css VariantCSS) CardVariant {
	cardMods.register("RegisterCardVariant", name, kindVariant, css)
	return CardVariant(name)
}

// RegisterStatusVariant registers a StatusVariant for StatusBadge, Tag, Callout
// and Notification. It panics like RegisterButtonVariant, and on an empty Color
// or an Icon holding `"`, `\` or a newline.
func RegisterStatusVariant(name string, css StatusVariantCSS) StatusVariant {
	if css.Color == "" {
		panic("ui: RegisterStatusVariant(" + name + "): Color is required")
	}
	if strings.ContainsAny(css.Icon, "\"\\\n\r") {
		panic("ui: RegisterStatusVariant(" + name + `): Icon must not contain '"', '\' or newlines`)
	}
	statusMods.register("RegisterStatusVariant", name, kindVariant, VariantCSS{})
	statusMods.mu.Lock()
	if statusMods.status == nil {
		statusMods.status = map[string]StatusVariantCSS{}
	}
	statusMods.status[name] = css
	statusMods.version.Add(1)
	statusMods.mu.Unlock()
	return StatusVariant(name)
}

type variantKind string

const (
	kindVariant variantKind = "Variant"
	kindSize    variantKind = "Size"
)

type variantSet struct {
	sheet    string
	reserved []string

	mu      sync.RWMutex
	sealed  bool
	version atomic.Uint64
	kinds   map[string]variantKind
	entries map[string]VariantCSS
	status  map[string]StatusVariantCSS
}

var (
	buttonMods = &variantSet{
		sheet:    "ui-button",
		reserved: []string{"primary", "secondary", "danger", "ghost", "small", "large"},
	}
	cardMods = &variantSet{
		sheet:    "ui-card",
		reserved: []string{"outlined", "flat", "row", "interactive"},
	}
	statusMods = &variantSet{
		sheet: "ui-badge, ui-tag, ui-callout, ui-notification",
		reserved: []string{
			"success", "warning", "danger", "info",
			"neutral", "interactive", "floating",
			"at-top-right", "at-top-left",
			"at-bottom-right", "at-bottom-left",
		},
	}
)

var (
	buttonClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{
			headless.PartRoot: "fui-button", headless.PartIcon: "fui-button__icon",
			"root--primary": "fui-button--primary", "root--secondary": "fui-button--secondary",
			"root--danger": "fui-button--danger", "root--ghost": "fui-button--ghost",
			"root--small": "fui-button--small", "root--large": "fui-button--large", "root--icon": "fui-button--icon",
		}
	}}
	fieldClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-field", headless.PartLabel: "fui-field__label", headless.PartHint: "fui-field__hint", headless.PartError: "fui-field__error"}
	}}
	formClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-form", headless.PartFormBody: "fui-form__body", headless.PartFormActions: "fui-form__actions"}
	}}
	inputClasses  = lazyClasses{fn: func() headless.Classes { return headless.Classes{headless.PartRoot: "fui-input"} }}
	selectClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-select", headless.PartOption: "fui-select__option"}
	}}
	inputGroupClasses        = lazyClasses{fn: func() headless.Classes { return headless.Classes{headless.PartRoot: "fui-input-group"} }}
	validationSummaryClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{
			headless.PartRoot: "fui-validation-summary", headless.PartTitle: "fui-validation-summary__title",
			headless.PartErrorList: "fui-validation-summary__list", headless.PartErrorItem: "fui-validation-summary__item", headless.PartErrorLink: "fui-validation-summary__link",
		}
	}}
	choiceClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-choice", headless.PartControl: "fui-choice__input", headless.PartText: "fui-choice__text", headless.PartHint: "fui-choice__hint"}
	}}
	switchClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-switch", headless.PartControl: "fui-switch__input", headless.PartText: "fui-switch__text"}
	}}
	choiceGroupClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-choice-group", headless.PartLabel: "fui-choice-group__legend"}
	}}
	passwordClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-password", headless.PartControl: "fui-password__input", headless.PartAffixButton: "fui-password__reveal"}
	}}
	oneTimeCodeClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{
			headless.PartRoot: "fui-otp", headless.PartOneTimeCodeCells: "fui-otp__cells",
			headless.PartOneTimeCodeCell: "fui-otp__cell", headless.PartOneTimeCodeSeparator: "fui-otp__sep", headless.PartControl: "fui-otp__input",
		}
	}}
	colorClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{headless.PartRoot: "fui-color", headless.PartControl: "fui-color__text", headless.PartAffixSwatch: "fui-color__swatch"}
	}}
	uploadClasses = lazyClasses{fn: func() headless.Classes {
		return headless.Classes{
			headless.PartRoot: "fui-upload", headless.PartDropZone: "fui-upload__zone", headless.PartText: "fui-upload__label",
			headless.PartDropCTA: "fui-upload__cta", headless.PartDropHint: "fui-upload__hint", headless.PartDropInput: "fui-upload__input",
			headless.PartDropList: "fui-upload__list", headless.PartDropClear: "fui-upload__clear", headless.PartStatus: "fui-upload__status",
			headless.PartDropPreview: "fui-upload__preview", headless.PartDropProgress: "fui-upload__progress",
			headless.PartDropProgressText: "fui-upload__progress-text", headless.PartDropStart: "fui-upload__action fui-button fui-button--primary fui-button--small",
			headless.PartDropPause:  "fui-upload__action fui-button fui-button--secondary fui-button--small",
			headless.PartDropCancel: "fui-upload__action fui-button fui-button--ghost fui-button--small",
			headless.PartDropRetry:  "fui-upload__action fui-button fui-button--secondary fui-button--small",
			headless.PartDropValues: "fui-upload__values",
		}
	}}
	textAreaClasses = lazyClasses{fn: func() headless.Classes { return headless.Classes{headless.PartRoot: "fui-textarea"} }}
	whenClasses     = lazyClasses{fn: func() headless.Classes { return headless.Classes{headless.PartRoot: "fui-when"} }}
)

func buttonClassTokens(variant ButtonVariant, size ButtonSize) string {
	variant = orPrimary(variant)
	return joinNonEmpty(
		buttonClasses.get().Class(headless.PartRoot),
		buttonClasses.get().Variant(headless.PartRoot, string(variant)),
		buttonClasses.get().Variant(headless.PartRoot, string(size)),
	)
}

func (s *variantSet) register(api, name string, kind variantKind, css VariantCSS) {
	if !validVariantName(name) {
		panic("ui: " + api + "(" + name + "): name must be non-empty lowercase letters, digits, or hyphens")
	}
	if api != "RegisterStatusVariant" {
		validateVariantCSS(api, name, css)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.reserved, name) {
		panic("ui: " + api + "(" + name + "): name collides with a built-in " + s.sheet + " class")
	}
	if _, dup := s.kinds[name]; dup {
		panic("ui: " + api + "(" + name + "): duplicate registration, the name is already registered")
	}
	if s.sealed {
		panic("ui: " + api + "(" + name + ") called after the " + s.sheet +
			" stylesheet was built. Register custom variants at package init, before the app serves")
	}
	if s.kinds == nil {
		s.kinds = map[string]variantKind{}
		s.entries = map[string]VariantCSS{}
	}
	s.kinds[name] = kind
	s.entries[name] = css
}

func validateVariantCSS(api, name string, css VariantCSS) {
	if len(css.Props) == 0 {
		panic("ui: " + api + "(" + name + "): Props must be non-empty")
	}
	for label, pairs := range map[string][]string{"Props": css.Props, "Hover": css.Hover, "Focus": css.Focus} {
		if len(pairs)%2 != 0 {
			panic("ui: " + api + "(" + name + "): " + label + " expects prop, value pairs; got an odd count")
		}
	}
}

func (s *variantSet) has(name string, kind variantKind) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.kinds[name] == kind
}

func (s *variantSet) sealAndSnapshot() []string {
	names, _, _ := s.snapshotAll()
	return names
}

func (s *variantSet) snapshotAll() ([]string, map[string]VariantCSS, map[string]StatusVariantCSS) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = true
	if len(s.kinds) == 0 {
		return nil, nil, nil
	}
	names := make([]string, 0, len(s.kinds))
	entries := make(map[string]VariantCSS, len(s.entries))
	status := make(map[string]StatusVariantCSS, len(s.status))
	for n := range s.kinds {
		names = append(names, n)
		if e, ok := s.entries[n]; ok {
			entries[n] = e
		}
		if st, ok := s.status[n]; ok {
			status[n] = st
		}
	}
	sort.Strings(names)
	return names, entries, status
}

func validVariantName(name string) bool {
	if name == "" || name[0] == '-' {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func orPrimary(v ButtonVariant) ButtonVariant {
	if v == "" {
		return ButtonPrimary
	}
	return v
}

func buttonVariant(component string, v ButtonVariant) ButtonVariant {
	v = orPrimary(v)
	checkButtonVariant(component, v)
	return v
}

func checkVariant[T ~string](component, label string, v T, builtIn []T, mods *variantSet, kind variantKind, hint string) {
	if slices.Contains(builtIn, v) || mods.has(string(v), kind) {
		return
	}
	panic("ui: " + component + " unknown " + label + " " + string(v) + ". Pick one of: " + hint)
}

func checkButtonVariant(component string, v ButtonVariant) {
	checkVariant(component, "Variant", v, []ButtonVariant{ButtonPrimary, ButtonSecondary, ButtonDanger, ButtonGhost},
		buttonMods, kindVariant, "primary, secondary, danger, ghost, or register it via ui.RegisterButtonVariant")
}

func checkButtonSize(component string, s ButtonSize) {
	checkVariant(component, "Size", s, []ButtonSize{ButtonSizeDefault, ButtonSizeSmall, ButtonSizeLarge},
		buttonMods, kindSize, "\"\" (default), small, large, or register it via ui.RegisterButtonSize")
}

func checkStatusVariant(component string, v StatusVariant) {
	checkVariant(component, "Variant", v, []StatusVariant{StatusSuccess, StatusWarning, StatusDanger, StatusInfo, StatusNeutral},
		statusMods, kindVariant, "success, warning, danger, info, neutral, or register it via ui.RegisterStatusVariant")
}

func checkCardVariant(v CardVariant) {
	checkVariant("Card", "Variant", v, []CardVariant{CardElevated, CardOutlined, CardFlat, CardRow},
		cardMods, kindVariant, "\"\" (elevated), outlined, flat, row, or register it via ui.RegisterCardVariant")
}

func registeredStatusIcon(v StatusVariant) string {
	statusMods.mu.RLock()
	defer statusMods.mu.RUnlock()
	return statusMods.status[string(v)].Icon
}

func registeredStatusColor(name string) (color string, ok bool) {
	statusMods.mu.RLock()
	defer statusMods.mu.RUnlock()
	entry, hit := statusMods.status[name]
	if !hit {
		return "", false
	}
	return style.DefaultTheme().ResolveAll(entry.Color), true
}

func customModsCSS(set *variantSet, sheet, classPrefix string, t style.Theme) string {
	names, entries, _ := set.snapshotAll()
	if len(names) == 0 {
		return ""
	}
	cs := style.NewComponentSheet(sheet, t)
	for _, n := range names {
		e := entries[n]
		cs.Rule("&." + classPrefix + "--" + n).Set(e.Props...)
		if len(e.Hover) > 0 {
			cs.Pseudo(":hover", e.Hover...)
		}
		if len(e.Focus) > 0 {
			cs.Pseudo(":focus-visible", e.Focus...)
		}
		cs.End()
	}
	return "\n" + cs.MustBuild()
}

func buttonModsCSS(t style.Theme) string {
	names, entries, _ := buttonMods.snapshotAll()
	if len(names) == 0 {
		return ""
	}
	ss := style.NewStyleSheet(t)
	for _, n := range names {
		e := entries[n]
		ss.Rule(".fui-button--" + n).Set(e.Props...)
		if len(e.Hover) > 0 {
			ss.Pseudo(":hover", e.Hover...)
		}
		if len(e.Focus) > 0 {
			ss.Pseudo(":focus-visible", e.Focus...)
		}
		ss.End()
	}
	return "\n" + ss.CSS()
}

func customStatusCSS(sheet, classPrefix string, t style.Theme) string {
	names, _, entries := statusMods.snapshotAll()
	if len(names) == 0 {
		return ""
	}
	cs := style.NewComponentSheet(sheet, t)
	for _, n := range names {
		e := entries[n]
		c, icon := e.Color, e.Icon
		if icon == "" {
			icon = "•"
		}
		switch sheet {
		case "ui-badge", "ui-tag":
			cs.Rule("&."+classPrefix+"--"+n).Set("background", statusTint(c, "15%", "85%"), "color", c, "border-color", statusTint(c, "30%", "70%")).End()
		case "ui-callout":
			cs.Rule("&."+classPrefix+"--"+n).Set("--ui-callout-accent", c, "--ui-callout-icon", `"`+icon+`"`).End()
		case "ui-notification":
			cs.Rule("&."+classPrefix+"--"+n).Set("border-inline-start-color", c).Child("."+classPrefix+"__icon", "background", c).End()
		}
	}
	return "\n" + cs.MustBuild()
}

func statusTint(color, accentPct, surfacePct string) string {
	return "color-mix(in oklab, " + color + " " + accentPct + ", var(--color-surface, #fff) " + surfacePct + ")"
}
