package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	sectionStyle      = lazyStyle{name: "ui-section", fn: sectionCSS}
	formFieldStyle    = lazyStyle{name: "ui-form-field", fn: formFieldCSS}
	formSectionStyle  = lazyStyle{name: "ui-form-section", fn: formSectionCSS}
	buttonStyle       = lazyStyle{name: "ui-button", fn: buttonCSS, load: registry.LoadAlways}
	statusBadgeStyle  = lazyStyle{name: "ui-badge", fn: statusBadgeCSS}
	emptyStateStyle   = lazyStyle{name: "ui-empty-state", fn: emptyStateCSS}
	calloutStyle      = lazyStyle{name: "ui-callout", fn: calloutCSS}
	statCardStyle     = lazyStyle{name: "ui-stat-card", fn: statCardCSS}
	avatarStyle       = lazyStyle{name: "ui-avatar", fn: avatarCSS}
	formStyle         = lazyStyle{name: "ui-form", fn: formCSS}
	notificationStyle = lazyStyle{name: "ui-notification", fn: notificationCSS}
	paginationStyle   = lazyStyle{name: "ui-pagination", fn: paginationCSS}
	dataTableStyle    = lazyStyle{name: "ui-data-table", fn: dataTableCSS}
	codeBlockStyle    = lazyStyle{name: "ui-code-block", fn: codeBlockCSS}
	skipLinkStyle     = lazyStyle{name: "ui-skip-link", fn: skipLinkCSS}
	themeToggleStyle  = lazyStyle{name: "ui-theme-toggle", fn: themeToggleCSS}
	backToTopStyle    = lazyStyle{name: "ui-back-to-top", fn: backToTopCSS}
	stepWizardStyle   = lazyStyle{name: "ui-step-wizard", fn: stepWizardCSS}
	formRepeaterStyle = lazyStyle{name: "ui-form-repeater", fn: formRepeaterCSS}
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
