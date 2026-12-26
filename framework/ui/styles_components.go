package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	sectionStyle      = registry.RegisterStyle("ui-section", sectionCSS)
	formFieldStyle    = registry.RegisterStyle("ui-form-field", formFieldCSS)
	formSectionStyle  = registry.RegisterStyle("ui-form-section", formSectionCSS)
	buttonStyle       = registry.RegisterStyle("ui-button", buttonCSS, registry.WithLoad(registry.LoadAlways))
	statusBadgeStyle  = registry.RegisterStyle("ui-badge", statusBadgeCSS)
	emptyStateStyle   = registry.RegisterStyle("ui-empty-state", emptyStateCSS)
	calloutStyle      = registry.RegisterStyle("ui-callout", calloutCSS)
	statCardStyle     = registry.RegisterStyle("ui-stat-card", statCardCSS)
	avatarStyle       = registry.RegisterStyle("ui-avatar", avatarCSS)
	formStyle         = registry.RegisterStyle("ui-form", formCSS)
	notificationStyle = registry.RegisterStyle("ui-notification", notificationCSS)
	_                 = registry.RegisterStyle("ui-toast-stack", toastStackCSS)
	paginationStyle   = registry.RegisterStyle("ui-pagination", paginationCSS)
	dataTableStyle    = registry.RegisterStyle("ui-data-table", dataTableCSS)
	codeBlockStyle    = registry.RegisterStyle("ui-code-block", codeBlockCSS)
	skipLinkStyle     = registry.RegisterStyle("ui-skip-link", skipLinkCSS)
	themeToggleStyle  = registry.RegisterStyle("ui-theme-toggle", themeToggleCSS)
	backToTopStyle    = registry.RegisterStyle("ui-back-to-top", backToTopCSS)
	stepWizardStyle   = registry.RegisterStyle("ui-step-wizard", stepWizardCSS)
	formRepeaterStyle = registry.RegisterStyle("ui-form-repeater", formRepeaterCSS)
	_                 = registry.RegisterStyle("ui-dictate", dictateCSS)
)

func buttonCSS(t style.Theme) string {
	return staticCSS("button.css") +
		buttonModsCSS(t)
}

func dictateCSS(_ style.Theme) string {
	return staticCSS("dictate.css")
}

func codeBlockCSS(_ style.Theme) string {
	return staticCSS("codeBlock.css")
}

func sectionCSS(_ style.Theme) string {
	return staticCSS("section.css")
}

func formFieldCSS(theme style.Theme) string {
	return staticCSS("formField.css") + style.TextControlCSS(".fui-input", theme) + staticCSS("formField_2.css")
}

func formSectionCSS(_ style.Theme) string {
	return staticCSS("formSection.css")
}

func statusBadgeCSS(t style.Theme) string {
	return staticCSS("statusBadge.css") + customStatusCSS("ui-badge", "fui-badge", t)
}

func emptyStateCSS(_ style.Theme) string {
	return staticCSS("emptyState.css")
}

func calloutCSS(t style.Theme) string {
	return staticCSS("callout.css") + customStatusCSS("ui-callout", "fui-callout", t)
}

func statCardCSS(_ style.Theme) string {
	return staticCSS("statCard.css")
}

func avatarCSS(_ style.Theme) string {
	return staticCSS("avatar.css")
}

func formCSS(_ style.Theme) string {
	return staticCSS("form.css")
}

func notificationCSS(t style.Theme) string {
	return staticCSS("notification.css") + customStatusCSS("ui-notification", "fui-notification", t)
}

func toastStackCSS(_ style.Theme) string {
	return staticCSS("toastStack.css")
}

func dataTableCSS(_ style.Theme) string {
	return staticCSS("dataTable.css") + inlineScrollEdgesCSS(`[data-cui-comp="ui-data-table"] .fui-data-table__scroll`)
}

func paginationCSS(_ style.Theme) string {
	return staticCSS("pagination.css")
}

func skipLinkCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-skip-link"] {
  position: absolute;
` +
		//gofastr:allow(GOFASTR1823) off-stage parking offset, not a look value: any far-off-stage length works, and no theme should restyle where the unread skip link waits
		`  inset-inline-start: -9999px;
  top: auto;
  width: 1px;
  height: 1px;
  overflow: clip;
  z-index: calc(var(--z-toast, 500) + 1);
}
:where([data-cui-comp="ui-skip-link"]):focus {
  position: fixed;
  inset-block-start: calc(var(--spacing-sm, 4px) + var(--fui-safe-block-start, 0px));
  inset-inline-start: calc(var(--spacing-sm, 4px) + var(--fui-safe-inline-start, 0px));
  width: auto;
  height: auto;
  padding: var(--spacing-md, 8px) var(--spacing-lg, 16px);
  background: var(--color-primary, #18181B);
  color: var(--color-primary-fg, #fff);
  border-radius: var(--radii-md, 8px);
  box-shadow: var(--shadow-md);
  font-weight: var(--font-weight-semibold, 600);
  font-size: var(--text-sm, .875rem);
  text-decoration: none;
}
:where([data-cui-comp="ui-skip-link"]):focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle, currentColor);
  outline-offset: var(--stroke-focus-offset, 2px);
}
@media (forced-colors: active) {
  :where([data-cui-comp="ui-skip-link"]):focus {
    border: var(--stroke-thick, 2px) solid Highlight;
  }
}`
}

func themeToggleCSS(_ style.Theme) string {
	return staticCSS("themeToggle.css") + inlineScrollEdgesCSS(`:where([data-cui-comp="ui-theme-toggle"]).fui-theme-toggle--pill`)
}

func inlineScrollEdgesCSS(selector string) string {
	return `
@supports (animation-timeline: scroll(self inline)) {
  @media (forced-colors: none) {
    ` + selector + staticCSS("inlineScrollEdges.css") + selector + `:dir(rtl) { --fui-scroll-fade-direction: to left; }
    ` + selector + staticCSS("inlineScrollEdges_2.css")
}

func backToTopCSS(_ style.Theme) string {
	return staticCSS("backToTop.css")
}
