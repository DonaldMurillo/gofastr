package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	sectionStyle      = registry.LazyStyle{Name: "ui-section", CSS: sectionCSS}
	formFieldStyle    = registry.LazyStyle{Name: "ui-form-field", CSS: formFieldCSS}
	formSectionStyle  = registry.LazyStyle{Name: "ui-form-section", CSS: formSectionCSS}
	buttonStyle       = registry.LazyStyle{Name: "ui-button", CSS: buttonCSS, Load: registry.LoadAlways}
	statusBadgeStyle  = registry.LazyStyle{Name: "ui-badge", CSS: statusBadgeCSS}
	emptyStateStyle   = registry.LazyStyle{Name: "ui-empty-state", CSS: emptyStateCSS}
	calloutStyle      = registry.LazyStyle{Name: "ui-callout", CSS: calloutCSS}
	statCardStyle     = registry.LazyStyle{Name: "ui-stat-card", CSS: statCardCSS}
	avatarStyle       = registry.LazyStyle{Name: "ui-avatar", CSS: avatarCSS}
	formStyle         = registry.LazyStyle{Name: "ui-form", CSS: formCSS}
	notificationStyle = registry.LazyStyle{Name: "ui-notification", CSS: notificationCSS}
	paginationStyle   = registry.LazyStyle{Name: "ui-pagination", CSS: paginationCSS}
	dataTableStyle    = registry.LazyStyle{Name: "ui-data-table", CSS: dataTableCSS}
	codeBlockStyle    = registry.LazyStyle{Name: "ui-code-block", CSS: codeBlockCSS}
	skipLinkStyle     = registry.LazyStyle{Name: "ui-skip-link", CSS: skipLinkCSS}
	themeToggleStyle  = registry.LazyStyle{Name: "ui-theme-toggle", CSS: themeToggleCSS}
	backToTopStyle    = registry.LazyStyle{Name: "ui-back-to-top", CSS: backToTopCSS}
	stepWizardStyle   = registry.LazyStyle{Name: "ui-step-wizard", CSS: stepWizardCSS}
	formRepeaterStyle = registry.LazyStyle{Name: "ui-form-repeater", CSS: formRepeaterCSS}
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
