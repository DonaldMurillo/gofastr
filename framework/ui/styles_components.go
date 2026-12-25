package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	sectionStyle = registerStaticStyle("ui-section", `[data-cui-comp="ui-section"] { display: grid; align-content: start; align-self: stretch; grid-template-columns: minmax(0, 1fr); gap: var(--spacing-lg, 16px); margin: var(--spacing-xl, 24px) 0; border: 0; scroll-margin-top: var(--ui-section-scroll-margin, calc(var(--ui-sticky-top, 0px) + var(--ui-sheet-bar-offset, 0px))); }
:where([data-cui-comp="ui-section"]).fui-section--compact { margin-block: 0; }
[data-cui-comp="ui-section"] .fui-section__head { display: grid; gap: var(--spacing-sm, 4px); }
[data-cui-comp="ui-section"] .fui-section__eyebrow { margin: 0; font-family: var(--ui-section-eyebrow-font, inherit); font-size: var(--ui-section-eyebrow-size, var(--text-sm)); font-weight: var(--ui-section-eyebrow-weight, var(--font-weight-medium)); letter-spacing: var(--ui-section-eyebrow-tracking, normal); color: var(--ui-section-eyebrow-color, var(--color-text-muted)); text-transform: var(--ui-section-eyebrow-case, none); }
[data-cui-comp="ui-section"] .fui-section__heading { margin: 0; font-size: var(--ui-section-heading-size, var(--text-lg, 1.125rem)); font-weight: var(--ui-section-heading-weight, 600); letter-spacing: var(--ui-section-heading-tracking, -0.01em); color: var(--color-text, #09090B); }
[data-cui-comp="ui-section"].fui-section--band, [data-cui-comp="ui-section"]:has(> .fui-section__head > .fui-section__eyebrow) { gap: var(--spacing-xl, 24px); }
[data-cui-comp="ui-section"].fui-section--band > .fui-section__head > .fui-section__heading, [data-cui-comp="ui-section"]:has(> .fui-section__head > .fui-section__eyebrow) > .fui-section__head > .fui-section__heading { font-size: var(--ui-section-heading-size, var(--text-3xl, 1.875rem)); letter-spacing: var(--ui-section-heading-tracking, -0.025em); line-height: var(--leading-tight, 1.2); }
[data-cui-comp="ui-section"].fui-section--overline > .fui-section__head > .fui-section__heading { font-size: var(--ui-section-overline-size, var(--text-xs, 0.75rem)); font-weight: var(--ui-section-overline-weight, 600); letter-spacing: var(--ui-section-overline-tracking, 0.06em); text-transform: uppercase; color: var(--ui-section-overline-color, var(--color-text-muted)); }
[data-cui-comp="ui-section"] .fui-section__description { margin: 0; color: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-section"] .fui-section__body { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--ui-section-body-gap, var(--ui-layout-gap-lg, var(--spacing-lg, 16px))); }`)
	formFieldStyle   = registry.RegisterStyle("ui-form-field", formFieldCSS)
	formSectionStyle = registerStaticStyle("ui-form-section", `.fui-form-section { margin: 0; min-inline-size: 0; display: flow-root; padding: var(--spacing-xl, 24px); border: var(--stroke-thin, 1px) solid var(--color-border); border-radius: var(--radii-xl); background: var(--color-surface); box-shadow: var(--shadow-xs); }
.fui-form-section__heading { float: inline-start; inline-size: 100%; margin: 0 0 var(--spacing-lg, 16px); padding: 0; font-size: var(--text-base, 1rem); font-weight: var(--font-weight-semibold); color: var(--color-text, #09090B); }
.fui-form-section__heading + * { clear: both; }
.fui-form-section__description { margin: 0 0 var(--spacing-lg, 16px); font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); }
.fui-form-section__fields { display: grid; gap: var(--spacing-md, 8px); }
.fui-form-section__heading:has(+ .fui-form-section__description) { margin-block-end: var(--spacing-sm, 4px); }`)
	buttonStyle      = registry.RegisterStyle("ui-button", buttonCSS, registry.WithLoad(registry.LoadAlways))
	statusBadgeStyle = registry.RegisterStyle("ui-badge", statusBadgeCSS)
	emptyStateStyle  = registerStaticStyle("ui-empty-state", `[data-cui-comp="ui-empty-state"] { display: grid; gap: var(--spacing-sm, 4px); justify-items: center; text-align: center; padding: var(--spacing-3xl, 48px) var(--spacing-lg, 16px); background: transparent; border: var(--stroke-thin, 1px) dashed var(--color-border, #E4E4E7); border-radius: var(--radii-xl); }
[data-cui-comp="ui-empty-state"] .fui-empty-state__title { margin: 0; font-size: var(--text-base, 1rem); font-weight: var(--font-weight-semibold); color: var(--color-text, #09090B); }
[data-cui-comp="ui-empty-state"] .fui-empty-state__description { margin: 0; font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); max-inline-size: 36ch; }
[data-cui-comp="ui-empty-state"] .fui-empty-state__action { margin-top: var(--spacing-md, 8px); }
[data-cui-comp="ui-empty-state"].fui-empty-state--compact { padding: var(--spacing-lg, 16px); border-radius: var(--radii-lg); }
.fui-empty-state--compact .fui-empty-state__title { font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-normal); color: var(--color-text-muted, #52525B); }`)
	calloutStyle  = registry.RegisterStyle("ui-callout", calloutCSS)
	statCardStyle = registerStaticStyle("ui-stat-card", `[data-cui-comp="ui-stat-card"] { display: grid; grid-template-columns: minmax(0, 1fr); align-content: start; block-size: 100%; box-sizing: border-box; gap: var(--spacing-sm, 4px); padding: var(--spacing-xl, 24px); background: var(--color-surface); border: var(--stroke-thin, 1px) solid var(--color-border); border-radius: var(--radii-xl); box-shadow: var(--shadow-xs); }
[data-cui-comp="ui-stat-card"].fui-stat-card--plain { border: 0; border-radius: 0; background: transparent; box-shadow: none; }
@media (max-width: 45rem) {
  [data-cui-comp="ui-stat-card"].fui-stat-card--plain { padding: var(--spacing-lg, 16px); }
  [data-cui-comp="ui-stat-card"].fui-stat-card--plain .fui-stat-card__value { font-size: var(--text-2xl); }
}
[data-cui-comp="ui-stat-card"] .fui-stat-card__label { margin: 0; font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); color: var(--color-text-muted); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__head { display: flex; flex-wrap: wrap; align-items: center; gap: var(--spacing-sm, 4px) var(--spacing-md, 8px); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__head > .fui-stat-card__label { flex: 1 1 auto; min-inline-size: 0; }
[data-cui-comp="ui-stat-card"].fui-stat-card--tile .fui-stat-card__head { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; grid-template-areas: "icon . action" "label label label"; row-gap: var(--spacing-md, 8px); }
[data-cui-comp="ui-stat-card"].fui-stat-card--tile .fui-stat-card__icon { grid-area: icon; justify-content: center; align-items: center; inline-size: var(--ui-stat-card-tile-size, 2rem); block-size: var(--ui-stat-card-tile-size, 2rem); border-radius: var(--radii-md, 8px); background: var(--color-surface-soft); border: var(--stroke-thin, 1px) solid var(--color-border); }
[data-cui-comp="ui-stat-card"].fui-stat-card--tile .fui-stat-card__head > .fui-stat-card__label { grid-area: label; color: var(--color-text); font-weight: var(--font-weight-semibold); }
[data-cui-comp="ui-stat-card"].fui-stat-card--tile .fui-stat-card__head > :not(.fui-stat-card__icon):not(.fui-stat-card__label) { grid-area: action; }
[data-cui-comp="ui-stat-card"] .fui-stat-card__icon { display: inline-flex; color: var(--color-text-muted); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__link { color: inherit; text-decoration: none; }
[data-cui-comp="ui-stat-card"] .fui-stat-card__link:hover { color: var(--color-text); text-decoration: underline; }
[data-cui-comp="ui-stat-card"] .fui-stat-card__value { margin: 0; font-size: var(--text-3xl); font-weight: var(--font-weight-semibold); font-variant-numeric: tabular-nums; letter-spacing: var(--tracking-tight, -0.02em); line-height: var(--leading-tight, 1.2); color: var(--color-text); overflow-wrap: anywhere; }
[data-cui-comp="ui-stat-card"] .fui-stat-card__trend { margin: 0; font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__trend--up { color: var(--color-success, #166534); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__trend--down { color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-stat-card"] .fui-stat-card__trend--flat { color: var(--color-text-muted, #52525B); }`)
	avatarStyle = registerStaticStyle("ui-avatar", `[data-cui-comp="ui-avatar"] { position: relative; display: inline-flex; align-items: center; justify-content: center; border-radius: var(--radii-full, 9999px); background: var(--ui-avatar-bg, var(--color-surface-soft, #F4F4F5)); color: var(--ui-avatar-fg, var(--color-text-muted, #52525B)); font-weight: var(--font-weight-semibold); font-size: var(--text-xs, 0.75rem); flex-shrink: 0; inline-size: var(--ui-avatar-size, 2.5rem); block-size: var(--ui-avatar-size, 2.5rem); }
:where([data-cui-comp="ui-avatar"]).fui-avatar--sm { inline-size: var(--ui-avatar-size-sm, 1.5rem); block-size: var(--ui-avatar-size-sm, 1.5rem); font-size: var(--text-xs, 0.75rem); }
:where([data-cui-comp="ui-avatar"]).fui-avatar--lg { inline-size: var(--ui-avatar-size-lg, 3rem); block-size: var(--ui-avatar-size-lg, 3rem); font-size: var(--text-base, 1rem); }
:where([data-cui-comp="ui-avatar"]).fui-avatar--square, [data-cui-comp="ui-avatar"].fui-avatar--square .fui-avatar__img { border-radius: var(--radii-md, 8px); }
:where([data-cui-comp="ui-avatar"]).fui-avatar--xl { inline-size: var(--ui-avatar-size-xl, 4rem); block-size: var(--ui-avatar-size-xl, 4rem); font-size: var(--text-lg, 1.125rem); }
[data-cui-comp="ui-avatar"] .fui-avatar__img { width: 100%; height: 100%; object-fit: cover; border-radius: var(--radii-full, 9999px); }
[data-cui-comp="ui-avatar"] .fui-avatar__initials { letter-spacing: var(--tracking-wide, 0.04em); }
[data-cui-comp="ui-avatar"] .fui-avatar__status { position: absolute; inset-block-end: 0.0625rem; inset-inline-end: 0.0625rem; inline-size: 25%; block-size: 25%; min-inline-size: var(--ui-avatar-status-min-size, 6px); min-block-size: var(--ui-avatar-status-min-size, 6px); max-inline-size: var(--ui-avatar-status-max-size, 12px); max-block-size: var(--ui-avatar-status-max-size, 12px); border-radius: var(--radii-full, 9999px); box-shadow: 0 0 0 0.14em var(--color-surface, #fff); }
[data-cui-comp="ui-avatar"] .fui-avatar__status--online { background: var(--color-success, #166534); }
[data-cui-comp="ui-avatar"] .fui-avatar__status--away { background: var(--color-warning, #854D0E); }
[data-cui-comp="ui-avatar"] .fui-avatar__status--busy { background: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-avatar"] .fui-avatar__status--offline { background: var(--color-text-muted, #52525B); }`)
	formStyle = registerStaticStyle("ui-form", `.fui-form { display: grid; gap: var(--spacing-xl, 24px); grid-template-columns: minmax(0, 1fr); max-inline-size: var(--ui-form-max, 42rem); }
.fui-form--wide { max-inline-size: none; }
.fui-form__body { display: grid; gap: var(--spacing-lg, 16px); grid-template-columns: minmax(0, 1fr); }
.fui-form__actions { display: flex; justify-content: flex-end; gap: var(--spacing-md, 8px); }
.fui-form[aria-busy="true"] .fui-button[type="submit"] { opacity: var(--opacity-disabled, 0.5); transition: opacity var(--duration-slow, 400ms) var(--duration-slow, 400ms); }
.fui-form--block-actions .fui-form__actions { display: grid; grid-template-columns: 1fr; }
.fui-form--block-actions .fui-form__actions .fui-button { width: 100%; box-sizing: border-box; }`)
	notificationStyle = registry.RegisterStyle("ui-notification", notificationCSS)
	_                 = registerStaticStyle("ui-toast-stack", `[data-cui-comp="ui-toast-stack"] { display: grid; gap: var(--spacing-md, 8px); pointer-events: none; inline-size: min(var(--ui-toast-width, 360px), calc(100vi - var(--spacing-sm, 4px) * 10)); }
[data-cui-comp="ui-toast-stack"] .fui-toast-stack__item { pointer-events: auto; animation: fui-toast-stack-in var(--duration-toast-enter, 220ms) var(--easing-ease-out, cubic-bezier(0.16, 1, 0.3, 1)); will-change: transform, opacity; }
[data-cui-comp="ui-toast-stack"] .fui-toast-stack__item[data-hui-toast-leaving] { animation: fui-toast-stack-out var(--duration-toast-exit, 180ms) var(--easing-ease-in, cubic-bezier(0.4, 0, 1, 1)) forwards; }
[class*="cui-pos-bottom"] [data-cui-comp="ui-toast-stack"] .fui-toast-stack__item { animation-name: fui-toast-stack-rise; }
[class*="cui-pos-bottom"] [data-cui-comp="ui-toast-stack"] .fui-toast-stack__item[data-hui-toast-leaving] { animation-name: fui-toast-stack-sink; }
@keyframes fui-toast-stack-in {
  from { opacity: 0; transform: translateY(-8px) scale(0.98); }
}
@keyframes fui-toast-stack-out {
  to { opacity: 0; transform: translateY(-6px) scale(0.98); }
}
@keyframes fui-toast-stack-rise {
  from { opacity: 0; transform: translateY(8px) scale(0.98); }
}
@keyframes fui-toast-stack-sink {
  to { opacity: 0; transform: translateY(6px) scale(0.98); }
}
`+cssReducedMotion(`[data-cui-comp="ui-toast-stack"] .fui-toast-stack__item, [data-cui-comp="ui-toast-stack"] .fui-toast-stack__item[data-hui-toast-leaving] { animation: none; }`))
	paginationStyle = registerStaticStyle("ui-pagination", `[data-cui-comp="ui-pagination"] .pagination { display: flex; flex-wrap: wrap; gap: var(--spacing-xs, 2px); margin: 0; font-size: var(--text-sm, 0.875rem); }
[data-cui-comp="ui-pagination"] .pagination a, [data-cui-comp="ui-pagination"] .pagination span { display: inline-flex; align-items: center; justify-content: center; min-inline-size: var(--fui-density-control-h, var(--spacing-touch-target)); min-block-size: var(--fui-density-control-h, var(--spacing-touch-target)); padding: 0 calc(var(--spacing-sm, 4px) * 3); border-radius: var(--radii-md); border: var(--stroke-thin, 1px) solid transparent; background: transparent; text-decoration: none; color: var(--color-text); font: inherit; font-size: inherit; font-weight: var(--font-weight-medium); cursor: pointer; transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
[data-cui-comp="ui-pagination"] .pagination span { cursor: default; }
[data-cui-comp="ui-pagination"] .pagination a:hover { background: var(--color-surface-soft); }
`+cssFocusRing(`[data-cui-comp="ui-pagination"] .pagination a:focus-visible`)+`[data-cui-comp="ui-pagination"] .pagination [aria-current="page"] { background: var(--color-surface); border-color: var(--color-border); box-shadow: var(--shadow-xs); }
[data-cui-comp="ui-pagination"] .pagination [aria-disabled="true"] { color: var(--color-text-muted, #52525B); opacity: var(--opacity-disabled, 0.5); cursor: not-allowed; }
[data-cui-comp="ui-pagination"] .pagination-gap { border: 0; cursor: default; }
`)
	dataTableStyle = registerStaticStyle("ui-data-table", `[data-cui-comp="ui-data-table"] { display: grid; gap: var(--spacing-md, 8px); }
[data-cui-comp="ui-data-table"] .fui-data-table__scroll { position: relative; overflow: auto; max-block-size: var(--ui-data-table-max-block-size, none); border: var(--stroke-thin, 1px) solid var(--color-border); border-radius: var(--radii-lg); background: var(--color-surface); }
[data-cui-comp="ui-data-table"].fui-data-table--flush .fui-data-table__scroll { border: 0; border-radius: 0; background: transparent; }
`+cssFocusRing(`[data-cui-comp="ui-data-table"] .fui-data-table__scroll:focus-visible`)+`[data-cui-comp="ui-data-table"] .fui-data-table__table { width: 100%; border-collapse: collapse; font-size: var(--text-sm); }
[data-cui-comp="ui-data-table"] .fui-data-table__caption { text-align: start; padding: calc(var(--spacing-sm, 4px) * 2.5) var(--spacing-lg, 16px); font-size: var(--text-sm); font-weight: var(--font-weight-medium); color: var(--color-text-muted); background: var(--color-surface-soft); border-bottom: var(--stroke-thin, 1px) solid var(--color-border); caption-side: top; }
[data-cui-comp="ui-data-table"] .fui-data-table__table th, [data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])) { box-sizing: border-box; padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px); text-align: start; vertical-align: middle; border-bottom: var(--stroke-thin, 1px) solid var(--color-border); }
[data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])) { padding-block: var(--spacing-sm, 4px); block-size: calc(var(--fui-density-control-h, var(--spacing-touch-target)) + 2 * var(--spacing-sm, 4px)); white-space: nowrap; }
[data-cui-comp="ui-data-table"].is-empty .fui-data-table__scroll { container-type: inline-size; }
[data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])).fui-data-table__empty { white-space: normal; block-size: auto; }
[data-cui-comp="ui-data-table"] .fui-data-table__empty > * { position: sticky; inset-inline-start: var(--spacing-lg, 16px); max-inline-size: calc(100cqi - 2 * var(--spacing-lg, 16px)); }
[data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])).is-wrap { white-space: normal; overflow-wrap: anywhere; min-inline-size: var(--ui-data-table-wrap-width, 16rem); }
[data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])).is-truncate { max-inline-size: var(--ui-data-table-truncate-width, 20rem); overflow: hidden; text-overflow: ellipsis; }
[data-cui-comp="ui-data-table"] .fui-data-table__table :is(td, th:where([scope="row"])).is-truncate > code:not([hidden]) { display: inline-block; max-inline-size: 100%; overflow: hidden; text-overflow: ellipsis; vertical-align: middle; }
[data-cui-comp="ui-data-table"] .fui-data-table__table tbody tr:last-child :is(td, th:where([scope="row"])) { border-bottom: 0; }
[data-cui-comp="ui-data-table"] .fui-data-table__table thead { position: sticky; inset-block-start: 0; z-index: 1; }
[data-cui-comp="ui-data-table"] .fui-data-table__table tbody th[scope="row"] { font-weight: var(--font-weight-medium); }
[data-cui-comp="ui-data-table"] .fui-data-table__table thead th { block-size: var(--fui-density-control-h, var(--spacing-touch-target)); padding-block: 0; font-weight: var(--font-weight-medium); color: var(--color-text-muted); background: var(--color-surface-soft); box-shadow: 1px 0 0 var(--color-surface-soft); white-space: nowrap; }
[data-cui-comp="ui-data-table"] .fui-data-table__table tbody tr { transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
[data-cui-comp="ui-data-table"] .fui-data-table__table tbody tr:hover { background: color-mix(in oklab, var(--color-surface-soft) 50%, transparent); }
[data-cui-comp="ui-data-table"] .fui-data-table__table .is-align-end { text-align: end; }
[data-cui-comp="ui-data-table"] .fui-data-table__table .is-fit { inline-size: 1%; }
[data-cui-comp="ui-data-table"] .fui-data-table__select { display: inline-flex; align-items: center; min-block-size: var(--fui-density-control-h, var(--spacing-touch-target)); vertical-align: middle; cursor: pointer; }
[data-cui-comp="ui-data-table"] .fui-data-table__table .is-align-center { text-align: center; }
[data-cui-comp="ui-data-table"] .fui-data-table__sort { display: inline-flex; align-items: center; min-block-size: var(--fui-density-control-h, var(--spacing-touch-target)); min-inline-size: var(--fui-density-control-h, var(--spacing-touch-target)); gap: var(--spacing-sm, 0.25rem); box-sizing: border-box; background: transparent; border: 0; padding: 0 var(--spacing-sm, 0.25rem); margin-inline: calc(-1 * var(--spacing-sm, 0.25rem)); color: inherit; font: inherit; text-align: inherit; text-decoration: none; cursor: pointer; }
[data-cui-comp="ui-data-table"] .fui-data-table__sort:hover { color: var(--color-text, #09090B); text-decoration: none; }
`+cssFocusRing(`[data-cui-comp="ui-data-table"] .fui-data-table__sort:focus-visible`)+`[data-cui-comp="ui-data-table"] .fui-data-table__table thead th .fui-data-table__sort::after { content: ""; flex: none; inline-size: var(--ui-data-table-sort-icon-size, 14px); block-size: var(--ui-data-table-sort-icon-size, 14px); background: currentColor; opacity: var(--opacity-muted, 0.6); -webkit-mask: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpolyline points='7 15 12 20 17 15'/%3E%3Cpolyline points='7 9 12 4 17 9'/%3E%3C/svg%3E") center / contain no-repeat; mask: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpolyline points='7 15 12 20 17 15'/%3E%3Cpolyline points='7 9 12 4 17 9'/%3E%3C/svg%3E") center / contain no-repeat; }
`+cssForcedColors(`[data-cui-comp="ui-data-table"] .fui-data-table__table thead th .fui-data-table__sort::after { forced-color-adjust: none; background: CanvasText; }`)+`[data-cui-comp="ui-data-table"] .fui-data-table__table thead th[aria-sort="ascending"] .fui-data-table__sort::after { opacity: 1; -webkit-mask-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cline x1='12' y1='19' x2='12' y2='5'/%3E%3Cpolyline points='5 12 12 5 19 12'/%3E%3C/svg%3E"); mask-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cline x1='12' y1='19' x2='12' y2='5'/%3E%3Cpolyline points='5 12 12 5 19 12'/%3E%3C/svg%3E"); }
[data-cui-comp="ui-data-table"] .fui-data-table__table thead th[aria-sort="descending"] .fui-data-table__sort::after { opacity: 1; -webkit-mask-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cline x1='12' y1='5' x2='12' y2='19'/%3E%3Cpolyline points='19 12 12 19 5 12'/%3E%3C/svg%3E"); mask-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 24 24' fill='none' stroke='black' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cline x1='12' y1='5' x2='12' y2='19'/%3E%3Cpolyline points='19 12 12 19 5 12'/%3E%3C/svg%3E"); }
[data-cui-comp="ui-data-table"] .fui-data-table__table thead th[aria-sort="ascending"], [data-cui-comp="ui-data-table"] .fui-data-table__table thead th[aria-sort="descending"] { color: var(--color-text); }
[data-cui-comp="ui-data-table"] .fui-data-table__footer { display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: var(--spacing-sm, 4px) var(--spacing-md, 8px); }
[data-cui-comp="ui-data-table"] .fui-data-table__note { margin: 0; font-size: var(--text-xs, 0.75rem); color: var(--color-text-muted); }
[data-cui-comp="ui-data-table"] .fui-data-table__summary { margin-inline-end: auto; font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted); font-variant-numeric: tabular-nums; }
[data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__scroll { container-type: inline-size; overflow-x: auto; }
@container (max-width: 640px) {
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table, [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table tbody, [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table tr, [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])) { display: block; inline-size: 100%; box-sizing: border-box; white-space: normal; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__caption:not(.fui-visually-hidden) { display: block; box-sizing: border-box; inline-size: 100%; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table thead { position: absolute; inline-size: 1px; block-size: 1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table thead:focus-within { position: static; display: block; inline-size: auto; block-size: auto; overflow: visible; clip-path: none; padding-block-start: var(--spacing-sm, 4px); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table thead:focus-within tr { display: flex; flex-wrap: wrap; column-gap: var(--spacing-md, 8px); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table thead:focus-within th { display: block; border: 0; background: transparent; box-shadow: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table thead:focus-within th:empty { display: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table tr { border: var(--stroke-thin, 1px) solid var(--color-border); border-radius: var(--radii-lg); margin-block-end: var(--spacing-md, 8px); padding: var(--spacing-sm, 4px) calc(var(--spacing-sm, 4px) * 3); background: var(--color-surface); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table tbody tr:hover { background: var(--color-surface, #FFFFFF); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])) { display: flex; align-items: baseline; justify-content: space-between; gap: var(--spacing-md, 8px); block-size: auto; padding-block: var(--spacing-sm, 4px); padding-inline: 0; border-block-end: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); text-align: end; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])):last-child { border-block-end: 0; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"]))::before { content: attr(data-label); font-weight: var(--font-weight-medium); color: var(--color-text-muted); text-align: start; flex: 0 0 auto; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])):not([data-label])::before { content: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])):not([data-label]) { justify-content: flex-end; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__value { min-inline-size: 0; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"])):not([data-label]) > .fui-data-table__value { display: contents; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-cards .fui-data-table__table :is(td, th:where([scope="row"]))[colspan] { display: block; text-align: start; }
}
[data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__scroll { container-type: inline-size; overflow-x: auto; }
@container (max-width: 720px) {
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__caption:not(.fui-visually-hidden) { display: block; box-sizing: border-box; inline-size: 100%; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table, [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody { display: block; inline-size: 100%; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table thead { position: absolute; inline-size: 1px; block-size: 1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table thead:focus-within { position: static; display: block; inline-size: auto; block-size: auto; overflow: visible; clip-path: none; padding-block-start: var(--spacing-sm, 4px); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table thead:focus-within tr { display: flex; flex-wrap: wrap; column-gap: var(--spacing-md, 8px); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table thead:focus-within th { display: block; border: 0; background: transparent; box-shadow: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table thead:focus-within th:empty { display: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr { display: grid; grid-template-columns: auto minmax(0, 1fr) auto auto; grid-template-areas: "lead title meta end" "lead subtitle detail end"; align-items: center; column-gap: calc(var(--spacing-sm, 4px) * 3); row-gap: var(--spacing-xs, 2px); padding: calc(var(--spacing-sm, 4px) * 3) calc(var(--spacing-sm, 4px) * 3.5); border-block-end: var(--stroke-thin, 1px) solid var(--color-border); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:not(:has(> .is-phone-lead)) { grid-template-columns: minmax(0, 1fr) auto auto; grid-template-areas: "title meta end" "subtitle detail end"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows.fui-data-table--flush .fui-data-table__table tbody tr { padding-inline: 0; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:last-child { border-block-end: 0; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])) { display: none; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"]))[class*="is-phone-"] { display: block; inline-size: auto; block-size: auto; min-inline-size: 0; padding: 0; border: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-wrap[class*="is-phone-"] { white-space: normal; overflow-wrap: anywhere; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"]))[class*="is-phone-"] > * { max-inline-size: 100%; vertical-align: middle; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-lead { grid-area: lead; display: flex; min-inline-size: max-content; overflow: visible; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-title { grid-area: title; font-weight: var(--font-weight-medium); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-subtitle { grid-area: subtitle; color: var(--color-text-muted); font-size: var(--text-sm, 0.875rem); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-meta { grid-area: meta; justify-self: end; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-detail { grid-area: detail; justify-self: end; color: var(--color-text-muted); font-size: var(--text-sm, 0.875rem); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-end { grid-area: end; min-inline-size: max-content; overflow: visible; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table .is-phone-title:last-child { grid-row: 1 / span 2; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:has(> :is(td, th:where([scope="row"]))[colspan]) { display: block; padding: 0; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"]))[colspan] { display: block; text-align: start; }
}
@container (max-width: 21rem) {
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr { grid-template-columns: auto minmax(0, 1fr) auto; grid-template-areas: "lead title end" "lead subtitle end"; column-gap: var(--spacing-md, 8px); }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:not(:has(> .is-phone-lead)) { grid-template-columns: minmax(0, 1fr) auto; grid-template-areas: "title end" "subtitle end"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:has(> .is-phone-meta, > .is-phone-detail) { grid-template-areas: "lead title end" "lead subtitle end" "lead meta end" "lead detail end"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:has(> .is-phone-meta, > .is-phone-detail):not(:has(> .is-phone-lead)) { grid-template-areas: "title end" "subtitle end" "meta end" "detail end"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-detail, [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table :is(td, th:where([scope="row"])).is-phone-meta { justify-self: start; }
}
@container (17rem <= width <= 21rem) {
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:not(:has(> .is-phone-end)) { grid-template-columns: auto minmax(0, 1fr) fit-content(40%); grid-template-areas: "lead title meta" "lead subtitle detail"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:not(:has(> .is-phone-end)):not(:has(> .is-phone-lead)) { grid-template-columns: minmax(0, 1fr) fit-content(40%); grid-template-areas: "title meta" "subtitle detail"; }
  [data-cui-comp="ui-data-table"].fui-data-table--responsive-rows .fui-data-table__table tbody tr:not(:has(> .is-phone-end)) > :is(.is-phone-meta, .is-phone-detail) { justify-self: end; }
}`+inlineScrollEdgesCSS(`[data-cui-comp="ui-data-table"] .fui-data-table__scroll`))
	codeBlockStyle = registerStaticStyle("ui-code-block", `[data-cui-comp="ui-code-block"] { display: block; overflow-x: auto; margin: 0; padding: var(--spacing-lg, 16px); background: var(--color-code-surface, #18181B); color: var(--color-code-text, #E4E4E7); border: var(--stroke-thin, 1px) solid var(--color-code-border, #27272A); border-radius: var(--radii-md, 8px); font-family: var(--font-mono, ui-monospace, monospace); font-size: var(--text-sm, 0.875rem); line-height: var(--leading-relaxed, 1.6); white-space: pre; tab-size: var(--ui-code-block-tab-size, 4); -webkit-text-size-adjust: 100%; }
[data-cui-comp="ui-code-block"] :is(.tok-kw, .tk-kw) { color: var(--tk-kw, #C792EA); }
[data-cui-comp="ui-code-block"] :is(.tok-fn, .tk-fn) { color: var(--tk-fn, #82AAFF); }
[data-cui-comp="ui-code-block"] :is(.tok-str, .tk-str) { color: var(--tk-str, #C3E88D); }
[data-cui-comp="ui-code-block"] :is(.tok-num, .tk-num) { color: var(--tk-num, #F78C6C); }
[data-cui-comp="ui-code-block"] :is(.tok-com, .tk-com) { color: var(--tk-com, #8C93B0); font-style: italic; }
[data-cui-comp="ui-code-block"] :is(.tok-name, .tk-type) { color: var(--tk-type, #FFCB6B); }
[data-cui-comp="ui-code-block"] .tk-pn { color: var(--tk-pn, inherit); }
[data-cui-comp="ui-code-block"].fui-code-block--framed { padding: 0; overflow: clip; white-space: normal; }
[data-cui-comp="ui-code-block"] .fui-code-block__head { display: flex; align-items: center; gap: calc(var(--spacing-sm, 4px) * 2.5); padding-block: calc(var(--spacing-sm, 4px) * 1.5); padding-inline: calc(var(--spacing-sm, 4px) * 3.5) var(--spacing-md, 8px); background: var(--ui-code-block-head-bg, var(--color-code-surface, #18181B)); border-bottom: var(--stroke-thin, 1px) solid var(--color-code-border, #27272A); font-size: var(--text-xs, 12px); color: color-mix(in oklab, var(--color-code-text, #E4E4E7) 62%, var(--color-code-surface, #18181B)); --ui-copy-btn-size: 32px; --ui-copy-btn-bg: transparent; --ui-copy-btn-border: transparent; --ui-copy-btn-shadow: none; --ui-copy-btn-hover-shadow: none; --ui-copy-btn-active-shadow: none; --ui-copy-btn-hover-translate: none; --ui-copy-btn-active-translate: none; --ui-copy-btn-color: color-mix(in oklab, var(--color-code-text, #E4E4E7) 62%, var(--color-code-surface, #18181B)); --ui-copy-btn-hover-bg: color-mix(in oklab, var(--color-code-text, #E4E4E7) 12%, transparent); --ui-copy-btn-hover-color: var(--color-code-text, #E4E4E7); }
[data-cui-comp="ui-code-block"] .fui-code-block__status { width: var(--ui-code-block-status-size, 7px); height: var(--ui-code-block-status-size, 7px); border-radius: var(--radii-full, 9999px); background: var(--ui-code-block-status-color, var(--color-success, #166534)); }
[data-cui-comp="ui-code-block"] .fui-code-block__file { color: var(--color-code-text, #E4E4E7); overflow-wrap: anywhere; }
[data-cui-comp="ui-code-block"] .fui-code-block__meta { margin-inline-start: auto; display: flex; flex-shrink: 0; align-items: center; gap: calc(var(--spacing-sm, 4px) * 2.5); }
[data-cui-comp="ui-code-block"] .fui-code-block__body { direction: ltr; display: block; margin: 0; padding: var(--spacing-md, 8px) var(--spacing-lg, 16px); background: var(--color-code-surface, #18181B); color: var(--color-code-text, #E4E4E7); white-space: pre; overflow-x: auto; }
[data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__body { counter-reset: ui-cb-ln; padding-inline-start: calc(var(--spacing-lg, 16px) + var(--ui-code-block-gutter-width, 28px) + var(--spacing-md, 8px)); }
[data-cui-comp="ui-code-block"].fui-code-block--scroll .fui-code-block__body { max-block-size: var(--ui-code-block-scroll-max, 26rem); overflow-y: auto; }
[data-cui-comp="ui-code-block"] .fui-code-block__body:focus-visible, [data-cui-comp="ui-code-block"]:focus-visible { outline: var(--stroke-focus, 2px) solid var(--color-code-text, #E4E4E7); outline-offset: calc(-1 * var(--stroke-focus, 2px)); }
[data-cui-comp="ui-code-block"] .fui-code-block__line { display: block; position: relative; min-block-size: 1lh; }
[data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line::before { counter-increment: ui-cb-ln; content: counter(ui-cb-ln); position: absolute; inset-inline-start: calc((var(--ui-code-block-gutter-width, 28px) + var(--spacing-md, 8px)) * -1); top: 0; width: var(--ui-code-block-gutter-width, 28px); text-align: end; color: var(--ui-code-block-gutter-color, color-mix(in oklab, var(--color-code-text, #E4E4E7) 45%, var(--color-code-surface, #18181B))); font-size: var(--text-xs, 0.75rem); user-select: none; }
[data-cui-comp="ui-code-block"] .fui-code-block__line--highlight { background: var(--ui-code-block-highlight-bg, color-mix(in oklab, var(--color-primary, #18181B) 14%, transparent)); margin-inline: calc(-1 * var(--spacing-lg, 16px)); padding-inline: var(--spacing-lg, 16px); }
[data-cui-comp="ui-code-block"] .fui-code-block__line--added { background: var(--ui-code-block-added-bg, color-mix(in oklab, var(--color-success, #166534) 12%, transparent)); margin-inline: calc(-1 * var(--spacing-lg, 16px)); padding-inline: var(--spacing-lg, 16px); }
[data-cui-comp="ui-code-block"] .fui-code-block__line--removed { background: var(--ui-code-block-removed-bg, color-mix(in oklab, var(--color-danger, #B91C1C) 12%, transparent)); margin-inline: calc(-1 * var(--spacing-lg, 16px)); padding-inline: var(--spacing-lg, 16px); }
[data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--highlight, [data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--added, [data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--removed { margin-inline-start: calc(-1 * (var(--spacing-lg, 16px) + var(--ui-code-block-gutter-width, 28px) + var(--spacing-md, 8px))); padding-inline-start: calc(var(--spacing-lg, 16px) + var(--ui-code-block-gutter-width, 28px) + var(--spacing-md, 8px)); }
[data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--highlight::before, [data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--added::before, [data-cui-comp="ui-code-block"].fui-code-block--numbered .fui-code-block__line--removed::before { inset-inline-start: var(--spacing-lg, 16px); }
[data-cui-comp="ui-code-block"] .fui-code-block__mark { background: var(--ui-code-block-mark-bg, color-mix(in oklab, var(--color-warning, #854D0E) 12%, transparent)); box-shadow: inset 0 calc(-1 * var(--stroke-thick, 2px)) 0 var(--color-warning, #854D0E); color: inherit; border-radius: var(--radii-sm, 6px); }
[data-cui-comp="ui-code-block"].fui-code-block--wrap, [data-cui-comp="ui-code-block"].fui-code-block--wrap .fui-code-block__body { white-space: pre-wrap; overflow-wrap: anywhere; }
`)
	skipLinkStyle = registerStaticStyle("ui-skip-link", `[data-cui-comp="ui-skip-link"] {
  position: absolute;
`+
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
}`)
	themeToggleStyle = registerStaticStyle("ui-theme-toggle", `[data-cui-comp="ui-theme-toggle"] { display: inline-flex; }
[data-cui-comp="ui-theme-toggle"] button, :where(button)[data-cui-comp="ui-theme-toggle"] { cursor: pointer; font: inherit; border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-md, 8px); background: var(--color-surface, #fff); color: var(--color-text, #09090B); padding: var(--spacing-xs, 2px); min-block-size: var(--fui-density-control-h, var(--spacing-touch-target, 44px)); min-inline-size: var(--fui-density-control-h, var(--spacing-touch-target, 44px)); display: inline-flex; align-items: center; justify-content: center; transition: background var(--duration-fast, 150ms), border-color var(--duration-fast, 150ms), box-shadow var(--duration-fast, 150ms), translate var(--duration-fast, 150ms); }
[data-cui-comp="ui-theme-toggle"] button:hover, button[data-cui-comp="ui-theme-toggle"]:hover { background: var(--color-surface-soft, #F4F4F5); }
:where(button)[data-cui-comp="ui-theme-toggle"]:hover { box-shadow: var(--ui-theme-toggle-hover-shadow, var(--ui-press-hover-shadow, none)); translate: var(--ui-theme-toggle-hover-translate, var(--ui-press-hover-translate, none)); }
:where(button)[data-cui-comp="ui-theme-toggle"]:active { box-shadow: var(--ui-theme-toggle-active-shadow, var(--ui-press-active-shadow, var(--ui-theme-toggle-hover-shadow, var(--ui-press-hover-shadow, none)))); translate: var(--ui-theme-toggle-active-translate, var(--ui-press-active-translate, var(--ui-theme-toggle-hover-translate, var(--ui-press-hover-translate, none)))); }
`+cssFocusRingHalf(`[data-cui-comp="ui-theme-toggle"] button:focus-visible`, `button[data-cui-comp="ui-theme-toggle"]:focus-visible`)+`[data-cui-comp="ui-theme-toggle"].fui-theme-toggle--icon { background: transparent; border-color: transparent; color: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-theme-toggle"].fui-theme-toggle--icon:hover { background: color-mix(in oklab, var(--color-text, #09090B) 7%, transparent); color: var(--color-text, #09090B); }
[data-cui-comp="ui-theme-toggle"] svg { width: var(--ui-theme-toggle-icon-size, 18px); height: var(--ui-theme-toggle-icon-size, 18px); }
[data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__moon { display: none; }
[data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__sun { display: block; }
html[data-color-scheme="light"] [data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__moon { display: block; }
html[data-color-scheme="light"] [data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__sun { display: none; }
[data-cui-comp="ui-theme-toggle"].fui-theme-toggle--label { padding-inline: var(--spacing-md, 8px); }
[data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__dark { display: none; }
html[data-color-scheme="dark"] [data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__light { display: none; }
html[data-color-scheme="dark"] [data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__dark { display: inline; }
:where([data-cui-comp="ui-theme-toggle"]).fui-theme-toggle--pill { display: inline-flex; flex-shrink: 0; max-inline-size: 100%; white-space: nowrap; border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-full, 9999px); overflow-x: auto; overscroll-behavior-x: contain; scrollbar-width: thin; background: var(--color-surface, #fff); padding: var(--ui-theme-toggle-track-inset, 2px); gap: var(--ui-theme-toggle-track-inset, 2px); }
[data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__option { flex-shrink: 0; border: none; border-radius: var(--radii-full, 9999px); padding: 0 var(--ui-theme-toggle-option-pad-inline, 0.75rem); font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); min-inline-size: auto; min-block-size: var(--ui-theme-toggle-option-min-height, 36px); background: transparent; }
[data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__option[aria-checked="true"] { background: var(--color-primary, #18181B); color: var(--color-primary-fg, #fff); }
:where([data-cui-comp="ui-theme-toggle"]).fui-theme-toggle--fill { display: flex; inline-size: 100%; box-sizing: border-box; }
[data-cui-comp="ui-theme-toggle"].fui-theme-toggle--fill .fui-theme-toggle__option { flex: 1 1 0; }
@media (pointer: coarse) {
  [data-cui-comp="ui-theme-toggle"] .fui-theme-toggle__option { min-block-size: var(--spacing-touch-target, 44px); }
}`+inlineScrollEdgesCSS(`:where([data-cui-comp="ui-theme-toggle"]).fui-theme-toggle--pill`))
	backToTopStyle = registerStaticStyle("ui-back-to-top", `[data-cui-comp="ui-back-to-top"] { position: fixed; z-index: var(--ui-back-to-top-z, var(--z-sticky, 200)); border: none; cursor: pointer; display: flex; align-items: center; justify-content: center; width: var(--ui-back-to-top-size, 2.75rem); height: var(--ui-back-to-top-size, 2.75rem); border-radius: var(--ui-back-to-top-radius, var(--radii-full, 9999px)); background: var(--ui-back-to-top-bg, var(--color-primary, #18181B)); color: var(--ui-back-to-top-fg, var(--color-primary-fg, #fff)); text-decoration: none; box-shadow: var(--shadow-md, 0 4px 6px -1px rgba(0,0,0,.1)); opacity: 0; visibility: hidden; transform: translateY(0.5rem); transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), visibility var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), transform var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); pointer-events: none; }
:where([data-cui-comp="ui-back-to-top"])[data-hui-back-to-top-visible] { opacity: 1; visibility: visible; transform: translateY(0); pointer-events: auto; }
@media (scripting: none) {
  [data-cui-comp="ui-back-to-top"] { opacity: 1; visibility: visible; transform: none; pointer-events: auto; }
}
@media (hover: hover) {
  [data-cui-comp="ui-back-to-top"]:hover { background: var(--ui-back-to-top-hover-bg, var(--ui-back-to-top-bg, var(--color-primary, #18181B))); box-shadow: var(--ui-back-to-top-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-lg, 0 10px 15px -3px rgba(0,0,0,.1)))); translate: var(--ui-back-to-top-hover-translate, var(--ui-press-hover-translate, none)); }
}
[data-cui-comp="ui-back-to-top"]:active { box-shadow: var(--ui-back-to-top-active-shadow, var(--ui-press-active-shadow, var(--ui-back-to-top-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-lg, 0 10px 15px -3px rgba(0,0,0,.1)))))); translate: var(--ui-back-to-top-active-translate, var(--ui-press-active-translate, var(--ui-back-to-top-hover-translate, var(--ui-press-hover-translate, none)))); }
`+cssFocusRing(`[data-cui-comp="ui-back-to-top"]:focus-visible`)+`[data-cui-comp="ui-back-to-top"] .fui-back-to-top__icon { display: inline-flex; align-items: center; justify-content: center; flex-shrink: 0; }
[data-cui-comp="ui-back-to-top"] svg { pointer-events: none; }
.fui-back-to-top--br, .fui-back-to-top--tr { inset-inline-end: calc(var(--btt-offset, var(--ui-back-to-top-offset, var(--spacing-lg, 16px))) + var(--fui-safe-inline-end, 0px)); }
.fui-back-to-top--bl, .fui-back-to-top--tl { inset-inline-start: calc(var(--btt-offset, var(--ui-back-to-top-offset, var(--spacing-lg, 16px))) + var(--fui-safe-inline-start, 0px)); }
.fui-back-to-top--br, .fui-back-to-top--bl, .fui-back-to-top--bc { inset-block-end: calc(var(--btt-offset, var(--ui-back-to-top-offset, var(--spacing-lg, 16px))) + var(--fui-safe-block-end, 0px)); }
.fui-back-to-top--bc { inset-inline: 0; margin-inline: auto; }
.fui-back-to-top--tr, .fui-back-to-top--tl { inset-block-start: calc(var(--ui-sticky-top, var(--fui-safe-block-start, 0px)) + var(--ui-sheet-bar-offset, 0px) + var(--btt-offset, var(--ui-back-to-top-offset, var(--spacing-lg, 16px)))); }
.fui-back-to-top--sm { width: var(--ui-back-to-top-size-sm, 2rem); height: var(--ui-back-to-top-size-sm, 2rem); }
.fui-back-to-top--sm svg { width: var(--ui-back-to-top-icon-size-sm, 14px); height: var(--ui-back-to-top-icon-size-sm, 14px); }
.fui-back-to-top--lg { width: var(--ui-back-to-top-size-lg, 3.5rem); height: var(--ui-back-to-top-size-lg, 3.5rem); }
.fui-back-to-top--lg svg { width: var(--ui-back-to-top-icon-size-lg, 24px); height: var(--ui-back-to-top-icon-size-lg, 24px); }
.fui-back-to-top--labelled { width: fit-content; height: auto; min-height: var(--ui-back-to-top-size, 2.75rem); padding: var(--spacing-sm, 4px) var(--spacing-lg, 16px); gap: var(--spacing-sm, 4px); font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); line-height: 1; white-space: nowrap; }
:where(.fui-back-to-top--sm).fui-back-to-top--labelled { min-height: var(--ui-back-to-top-size-sm, 2rem); padding-inline: var(--spacing-md, 8px); font-size: var(--text-xs, 0.75rem); }
:where(.fui-back-to-top--lg).fui-back-to-top--labelled { min-height: var(--ui-back-to-top-size-lg, 3.5rem); padding-inline: var(--spacing-xl, 24px); font-size: var(--text-base, 1rem); }
@media (pointer: coarse) {
  [data-cui-comp="ui-back-to-top"] { min-width: var(--spacing-touch-target, 44px); min-height: var(--spacing-touch-target, 44px); }
}
.fui-back-to-top--secondary { background: var(--color-surface, #fff); color: var(--color-text, #09090B); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); }
.fui-back-to-top--ghost { background: transparent; color: var(--color-text-muted, #52525B); box-shadow: none; }
@media (hover: hover) {
  .fui-back-to-top--secondary:hover { background: var(--color-surface-soft, #F4F4F5); border-color: var(--color-border-strong, #D4D4D8); }
  .fui-back-to-top--ghost:hover { background: var(--color-surface-soft, #F4F4F5); color: var(--color-text, #09090B); }
}
.fui-back-to-top--offset-none { --btt-offset: 0px; }
.fui-back-to-top--offset-sm { --btt-offset: var(--spacing-sm, 4px); }
.fui-back-to-top--offset-lg { --btt-offset: var(--spacing-xl, 24px); }
.fui-back-to-top--offset-xl { --btt-offset: var(--spacing-2xl, 32px); }
`+cssVisuallyHidden(`[data-cui-comp="ui-back-to-top"] .fui-visually-hidden`))
	stepWizardStyle   = registry.RegisterStyle("ui-step-wizard", stepWizardCSS)
	formRepeaterStyle = registry.RegisterStyle("ui-form-repeater", formRepeaterCSS)
	_                 = registerStaticStyle("ui-dictate", `.fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="recording"] { background: var(--color-danger); color: var(--color-danger-fg); border-color: var(--color-danger); box-shadow: 0 0 0 calc(var(--stroke-focus, 2px) + var(--fui-dictate-level, 0) * var(--ui-dictate-halo-max, 10px)) color-mix(in oklab, var(--color-danger) 35%, transparent); }
.fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="loading"], .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="transcribing"] { background: color-mix(in oklab, var(--color-primary) 18%, var(--color-surface)); color: var(--color-primary); border-color: var(--color-primary); animation: fui-dictate-pulse 1.2s var(--easing-ease-in-out, ease-in-out) infinite; }
.fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="error"] { color: var(--color-danger); border-color: var(--color-danger); }
[data-cui-dictate][data-state="recording"] { border-color: var(--color-danger); box-shadow: 0 0 0 var(--stroke-focus, 2px) color-mix(in oklab, var(--color-danger) 24%, transparent); }
[data-cui-dictate][data-state="loading"], [data-cui-dictate][data-state="transcribing"] { border-color: var(--color-primary); box-shadow: 0 0 0 var(--stroke-focus, 2px) color-mix(in oklab, var(--color-primary) 24%, transparent); }
[data-cui-dictate][data-state="error"] { border-color: var(--color-danger); }
@keyframes fui-dictate-pulse {
  0%, 100% { box-shadow: 0 0 0 0 color-mix(in oklab, var(--color-primary) 38%, transparent); }
  50% { box-shadow: 0 0 0 var(--ui-dictate-pulse-spread, 6px) color-mix(in oklab, var(--color-primary) 0%, transparent); }
}
.fui-dictate-status { display: inline-flex; align-items: center; gap: var(--spacing-sm, 4px); padding: var(--spacing-xs, 2px) var(--spacing-md, 8px); border-radius: var(--radii-full, 9999px); border: var(--stroke-thin, 1px) solid var(--color-border); background: var(--color-surface-soft); color: var(--color-text-muted); font-size: var(--text-xs, 0.75rem); font-family: var(--font-mono, ui-monospace, monospace); line-height: var(--leading-tight, 1.2); max-inline-size: 100%; }
.fui-dictate-status[hidden] { display: none; }
.fui-dictate-status[data-state="recording"] { border-color: color-mix(in oklab, var(--color-danger) 55%, var(--color-border)); background: color-mix(in oklab, var(--color-danger) 12%, var(--color-surface)); color: var(--color-danger); }
.fui-dictate-status[data-state="loading"], .fui-dictate-status[data-state="transcribing"] { border-color: color-mix(in oklab, var(--color-primary) 55%, var(--color-border)); background: color-mix(in oklab, var(--color-primary) 12%, var(--color-surface)); color: var(--color-primary); }
.fui-dictate-status[data-state="error"] { border-color: var(--color-danger); background: color-mix(in oklab, var(--color-danger) 10%, var(--color-surface)); color: var(--color-danger); }
.fui-dictate-status__dot { inline-size: var(--ui-dictate-dot-size, 8px); block-size: var(--ui-dictate-dot-size, 8px); border-radius: var(--radii-full, 9999px); background: currentColor; flex: none; }
.fui-dictate-status[data-state="loading"] .fui-dictate-status__dot, .fui-dictate-status[data-state="transcribing"] .fui-dictate-status__dot { inline-size: var(--ui-dictate-spinner-size, 10px); block-size: var(--ui-dictate-spinner-size, 10px); background: transparent; border: var(--stroke-thick, 2px) solid color-mix(in oklab, currentColor 30%, transparent); border-top-color: currentColor; animation: fui-dictate-spin 750ms linear infinite; }
.fui-dictate-status__bars { display: inline-flex; align-items: center; gap: calc(var(--spacing-sm, 4px) * 0.75); block-size: var(--ui-dictate-bar-height, 16px); }
.fui-dictate-status__bars[hidden], .fui-dictate-status__clock[hidden], .fui-dictate-status__track[hidden] { display: none; }
.fui-dictate-status__bar { inline-size: var(--ui-dictate-bar-width, 3px); block-size: var(--ui-dictate-bar-height, 16px); border-radius: var(--radii-full, 9999px); background: currentColor; transform: scaleY(0.28); transition: transform var(--duration-fast, 150ms) linear; }
.fui-dictate-status__clock { font-variant-numeric: tabular-nums; }
.fui-dictate-status__track { position: relative; inline-size: var(--ui-dictate-track-width, 3.5rem); block-size: var(--ui-dictate-track-height, 4px); border-radius: var(--radii-full, 9999px); overflow: hidden; background: color-mix(in oklab, currentColor 22%, transparent); flex: none; }
.fui-dictate-status__fill { display: block; block-size: 100%; inline-size: 0%; border-radius: var(--radii-full, 9999px); background: currentColor; transition: width var(--duration-fast, 150ms) var(--easing-ease-out, ease-out); }
.fui-dictate-status__track[data-indeterminate] .fui-dictate-status__fill { inline-size: 40%; animation: fui-dictate-slide 1.1s var(--easing-ease-in-out, ease-in-out) infinite; }
@keyframes fui-dictate-spin {
  to { transform: rotate(360deg); }
}
@keyframes fui-dictate-slide {
  0% { transform: translateX(-110%); }
  100% { transform: translateX(260%); }
}
`+cssReducedMotion(`.fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="loading"], .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="transcribing"], .fui-dictate-status[data-state="loading"] .fui-dictate-status__dot, .fui-dictate-status[data-state="transcribing"] .fui-dictate-status__dot, .fui-dictate-status__track[data-indeterminate] .fui-dictate-status__fill { animation: none; }`)+`@media (forced-colors: active) {
  .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="recording"], .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="loading"], .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="transcribing"], .fui-button:is([data-cui-dictate-trigger], [data-cui-dictate-auto])[data-state="error"] { outline: var(--stroke-focus, 2px) solid Highlight; outline-offset: var(--stroke-focus-offset, 2px); }
  .fui-dictate-status { border-color: CanvasText; }
  .fui-dictate-status__track { border: var(--stroke-thin, 1px) solid CanvasText; }
  .fui-dictate-status__fill, .fui-dictate-status__bar, .fui-dictate-status__dot { forced-color-adjust: none; background: Highlight; }
  .fui-dictate-status[data-state="loading"] .fui-dictate-status__dot, .fui-dictate-status[data-state="transcribing"] .fui-dictate-status__dot { background: transparent; border-color: GrayText; border-top-color: Highlight; }
}`)
)

func buttonCSS(t style.Theme) string {
	return `.fui-button { display: inline-flex; flex: 0 0 auto; align-items: center; justify-content: center; gap: var(--fui-density-gap); min-height: var(--fui-density-control-h); padding: var(--ui-control-padding-y, 10px) var(--spacing-lg); border: var(--stroke-thin, 1px) solid transparent; border-radius: var(--fui-button-radius); font: inherit; font-size: var(--text-sm); font-weight: var(--font-weight-medium); line-height: var(--leading-tight, 1.2); max-inline-size: 100%; overflow-wrap: break-word; cursor: pointer; text-decoration: none; text-transform: var(--ui-button-case, none); transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
.fui-button[hidden] { display: none; }
.fui-button:hover:not(:disabled, [aria-disabled="true"]) { translate: var(--ui-button-hover-translate, var(--ui-press-hover-translate, 0)); --fui-button-state-shadow: var(--ui-button-hover-shadow, var(--ui-press-hover-shadow, var(--ui-button-shadow, var(--shadow-xs)))); }
.fui-button:active:not(:disabled, [aria-disabled="true"]) { translate: var(--ui-button-active-translate, var(--ui-press-active-translate, var(--ui-button-hover-translate, var(--ui-press-hover-translate, 0)))); --fui-button-state-shadow: var(--ui-button-active-shadow, var(--ui-press-active-shadow, var(--ui-button-hover-shadow, var(--ui-press-hover-shadow, var(--ui-button-shadow, var(--shadow-xs)))))); }
` + cssFocusRing(`.fui-button:focus-visible`) + `.fui-button:disabled, .fui-button[aria-disabled="true"] { cursor: not-allowed; opacity: var(--opacity-disabled, 0.5); }
.fui-button[aria-busy="true"] { cursor: progress; }
.fui-button--primary { background: var(--fui-button-primary-bg); color: var(--fui-button-primary-fg); border-color: var(--fui-button-primary-border); box-shadow: var(--fui-button-state-shadow, var(--ui-button-shadow, var(--shadow-xs))); }
.fui-button--danger { background: var(--fui-button-danger-bg); color: var(--fui-button-danger-fg); border-color: var(--fui-button-danger-border); box-shadow: var(--fui-button-state-shadow, var(--ui-button-shadow, var(--shadow-xs))); }
.fui-button--primary:hover:not(:disabled, [aria-disabled="true"]), .fui-button--danger:hover:not(:disabled, [aria-disabled="true"]) { background-image: linear-gradient(color-mix(in oklab, currentColor 12%, transparent), color-mix(in oklab, currentColor 12%, transparent)); }
.fui-button--secondary { background: var(--color-surface); color: var(--color-text); border-color: var(--color-border); box-shadow: var(--fui-button-state-shadow, var(--ui-button-shadow, var(--shadow-xs))); }
.fui-button--until-dirty:not([data-hui-dirty]) { background: var(--color-surface-soft); color: var(--color-text); border-color: var(--color-border); }
.fui-button--ghost { background: transparent; color: var(--color-text); border-color: transparent; }
.fui-button--secondary:hover:not([aria-pressed="true"]), .fui-button--ghost:hover:not([aria-pressed="true"]) { background: var(--color-surface-soft); }
.fui-button--secondary[aria-pressed="true"], .fui-button--ghost[aria-pressed="true"] { background: var(--color-primary); color: var(--color-primary-fg); border-color: var(--color-primary); }
.fui-button--secondary[aria-pressed="true"]:hover:not(:disabled, [aria-disabled="true"]), .fui-button--ghost[aria-pressed="true"]:hover:not(:disabled, [aria-disabled="true"]) { background-image: linear-gradient(color-mix(in oklab, currentColor 12%, transparent), color-mix(in oklab, currentColor 12%, transparent)); }
.fui-button__icon { display: inline-flex; flex: 0 0 auto; }
.fui-button--small { min-height: auto; padding: calc(var(--spacing-sm, 4px) * 1.5) calc(var(--spacing-sm, 4px) * 2.5); gap: calc(var(--spacing-sm, 4px) * 1.5); }
.fui-button--large { min-height: var(--ui-button-large-min-height, 48px); padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-xl, 24px); font-size: var(--text-base); }
.fui-button--icon { min-inline-size: var(--fui-density-control-h); padding-inline: 0; }
.fui-button--small:where(.fui-button--icon) { min-inline-size: 0; padding: calc(var(--spacing-sm, 4px) * 1.5); }
` +
		buttonModsCSS(t)
}

func formFieldCSS(theme style.Theme) string {
	return `.fui-field { display: grid; grid-template-columns: var(--fui-field-columns); gap: var(--fui-density-gap) var(--spacing-md, 8px); }
.fui-field:has(> .fui-field__hint) > .fui-field__label { grid-row: var(--fui-field-label-row, auto); }
.fui-field__label { align-self: center; font-weight: var(--font-weight-medium); font-size: var(--text-sm, 0.875rem); color: var(--color-text, #09090B); overflow-wrap: break-word; }
.fui-field :is(input, select, textarea) { scroll-margin-block-start: calc(var(--ui-sticky-top, 0px) + 7rem); }
` + cssVisuallyHiddenNoBorder(`.fui-field--label-hidden > .fui-field__label`) + `.fui-field--label-hidden { grid-template-columns: minmax(0, 1fr); }
.fui-field.fui-field--label-hidden > :is(.fui-field__hint, .fui-field__error, [data-hui-field-error], [data-cui-dictate-auto], .fui-dictate-status) { grid-column: 1 / -1; }
.fui-field__label[data-required]::after { content: " *"; content: " *" / ""; color: var(--color-danger, #B91C1C); }
.fui-field > [data-cui-dictate-auto], .fui-field > .fui-dictate-status { grid-column: var(--fui-field-message-column); justify-self: start; }
.fui-field__hint, .fui-field__error, .fui-field > [data-hui-field-error] { grid-column: var(--fui-field-message-column); margin: 0; font-size: var(--text-sm, 0.875rem); }
.fui-field__hint { color: var(--color-text-muted, #52525B); }
.fui-field__error, .fui-field > [data-hui-field-error], form > [data-hui-field-error] { margin: 0; white-space: pre-line; font-size: var(--text-sm, 0.875rem); color: var(--color-danger, #B91C1C); }
.fui-field__error::first-letter, .fui-field > [data-hui-field-error]::first-letter { text-transform: uppercase; }
.fui-field__error:empty, .fui-field > [data-hui-field-error]:empty { min-block-size: calc(var(--text-sm, 0.875rem) * var(--leading-normal, 1.5)); min-block-size: 1lh; visibility: hidden; }
@media (max-width: 33rem) {
  .fui-field { grid-template-columns: minmax(0, 1fr); }
  .fui-field__hint, .fui-field__error, .fui-field > [data-hui-field-error], .fui-field > [data-cui-dictate-auto], .fui-field > .fui-dictate-status { grid-column: auto; }
  .fui-field:has(> .fui-field__hint) > .fui-field__label { grid-row: auto; }
}
` + style.TextControlCSS(".fui-input", theme) + `
.fui-input { display: block; width: 100%; max-width: 100%; min-width: 0; box-sizing: border-box; min-height: var(--fui-density-control-h); padding: var(--ui-control-padding-y, 10px) calc(var(--spacing-sm, 4px) * 3); border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle)); border-radius: var(--fui-field-radius); background: var(--color-surface); color: var(--color-text); box-shadow: var(--shadow-xs); transition: border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
.fui-input:is([type="date"], [type="datetime-local"], [type="time"], [type="month"], [type="week"]) { -webkit-appearance: none; appearance: none; text-align: start; }
.fui-input::-webkit-date-and-time-value { text-align: start; min-height: 1.5em; }
.fui-input::placeholder { color: var(--color-text-subtle); }
` + cssFocusRing(`.fui-input:focus-visible`) + `.fui-input:is(:user-invalid, [aria-invalid="true"]) { border-color: var(--color-danger, #B91C1C); box-shadow: inset 0 0 0 var(--stroke-thin, 1px) var(--color-danger, #B91C1C); }
.fui-input:disabled { background: var(--color-surface-soft, #F4F4F5); color: var(--color-text-muted, #52525B); opacity: var(--opacity-muted, 0.6); cursor: not-allowed; }
:where(.fui-field) .fui-input-group { inline-size: 100%; }
:where(.fui-input-group) > .fui-field { flex: 1; min-width: 0; }`
}

func statusBadgeCSS(t style.Theme) string {
	return `[data-cui-comp="ui-badge"] { display: inline-flex; inline-size: fit-content; align-items: center; padding: var(--spacing-xs, 2px) var(--spacing-md, 8px); border-radius: var(--radii-md); font-size: var(--text-xs, 0.75rem); font-weight: var(--font-weight-medium); line-height: var(--ui-badge-line-height, 1rem); text-transform: var(--ui-badge-case, none); border: var(--stroke-thin, 1px) solid transparent; white-space: nowrap; }
[data-cui-comp="ui-badge"].fui-badge--dot { gap: var(--spacing-sm, 4px); }
[data-cui-comp="ui-badge"].fui-badge--dot::before { content: ""; flex: none; inline-size: var(--ui-badge-dot-size, 0.375rem); block-size: var(--ui-badge-dot-size, 0.375rem); border-radius: 50%; background: currentColor; }
[data-cui-comp="ui-badge"].fui-badge--success { background: color-mix(in oklab, var(--color-success, #166534) 15%, var(--color-surface, #fff) 85%); color: color-mix(in oklab, var(--color-success, #166534) 55%, var(--color-text, #09090B) 45%); border-color: color-mix(in oklab, var(--color-success, #166534) 30%, var(--color-surface, #fff) 70%); }
[data-cui-comp="ui-badge"].fui-badge--warning { background: color-mix(in oklab, var(--color-warning, #854D0E) 15%, var(--color-surface, #fff) 85%); color: color-mix(in oklab, var(--color-warning, #854D0E) 55%, var(--color-text, #09090B) 45%); border-color: color-mix(in oklab, var(--color-warning, #854D0E) 30%, var(--color-surface, #fff) 70%); }
[data-cui-comp="ui-badge"].fui-badge--danger { background: color-mix(in oklab, var(--color-danger, #B91C1C) 15%, var(--color-surface, #fff) 85%); color: color-mix(in oklab, var(--color-danger, #B91C1C) 55%, var(--color-text, #09090B) 45%); border-color: color-mix(in oklab, var(--color-danger, #B91C1C) 30%, var(--color-surface, #fff) 70%); }
[data-cui-comp="ui-badge"].fui-badge--info { background: color-mix(in oklab, var(--color-info, #1D4ED8) 15%, var(--color-surface, #fff) 85%); color: color-mix(in oklab, var(--color-info, #1D4ED8) 55%, var(--color-text, #09090B) 45%); border-color: color-mix(in oklab, var(--color-info, #1D4ED8) 30%, var(--color-surface, #fff) 70%); }
[data-cui-comp="ui-badge"].fui-badge--neutral { background: var(--color-surface-soft, #F4F4F5); color: var(--color-text-muted, #52525B); border-color: var(--color-border, #E4E4E7); }` + customStatusCSS("ui-badge", "fui-badge", t)
}

func calloutCSS(t style.Theme) string {
	return `[data-cui-comp="ui-callout"] { display: grid; grid-template-columns: auto 1fr; align-items: start; column-gap: var(--spacing-md, 8px); row-gap: var(--spacing-xs, 2px); padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-lg); background: var(--color-surface); }
[data-cui-comp="ui-callout"][hidden] { display: none; }
[data-cui-comp="ui-callout"]::before { content: var(--ui-callout-icon, "i"); grid-row: 1 / span 2; display: inline-grid; place-items: center; inline-size: var(--ui-callout-icon-size, 18px); block-size: var(--ui-callout-icon-size, 18px); margin-block-start: 1px; font-family: var(--font-mono, ui-monospace, monospace); font-size: calc(var(--text-xs, 0.75rem) * 0.917); font-weight: var(--font-weight-bold); font-style: normal; line-height: 1; color: var(--ui-callout-accent, var(--color-text-muted, #52525B)); border: calc(1.5 * var(--stroke-thin, 1px)) solid currentColor; border-radius: var(--radii-full, 9999px); }
[data-cui-comp="ui-callout"] .fui-callout__head { grid-column: 2; display: grid; gap: var(--spacing-xs, 2px); }
[data-cui-comp="ui-callout"] .fui-callout__head:empty { display: none; }
[data-cui-comp="ui-callout"] .fui-callout__title { margin: 0; line-height: inherit; font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); color: var(--color-text, #09090B); }
[data-cui-comp="ui-callout"] .fui-callout__body { font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); grid-column: 2; }
[data-cui-comp="ui-callout"] .fui-callout__desc { margin: 0; grid-column: 2; font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-callout"].fui-callout--info { --ui-callout-accent: var(--color-info, #1D4ED8); --ui-callout-icon: "i"; }
[data-cui-comp="ui-callout"].fui-callout--success { --ui-callout-accent: var(--color-success, #166534); --ui-callout-icon: "✓"; }
[data-cui-comp="ui-callout"].fui-callout--warning { --ui-callout-accent: var(--color-warning, #854D0E); --ui-callout-icon: "!"; }
[data-cui-comp="ui-callout"].fui-callout--danger { --ui-callout-accent: var(--color-danger, #B91C1C); --ui-callout-icon: "!"; }
[data-cui-comp="ui-callout"].fui-callout--neutral { --ui-callout-accent: var(--color-text-muted, #52525B); --ui-callout-icon: "·"; }` + customStatusCSS("ui-callout", "fui-callout", t)
}

func notificationCSS(t style.Theme) string {
	return cssVisuallyHidden(`[data-cui-comp="ui-notification"] .fui-visually-hidden`) + `[data-cui-comp="ui-notification"] { display: grid; grid-template-columns: auto 1fr auto; align-items: start; column-gap: var(--spacing-md, 8px); row-gap: var(--spacing-xs, 2px); padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px); border-radius: var(--radii-lg, 10px); background: var(--color-surface, #FFFFFF); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); box-shadow: var(--shadow-md); max-inline-size: var(--ui-notification-max-width, 28rem); }
[data-cui-comp="ui-notification"] .fui-notification__icon { display: inline-flex; align-items: center; justify-content: center; inline-size: var(--ui-notification-icon-size, 1.25rem); block-size: var(--ui-notification-icon-size, 1.25rem); color: var(--ui-notification-tone, var(--color-info, #1D4ED8)); font-weight: var(--font-weight-bold); font-size: var(--text-base, 1rem); line-height: 1; }
[data-cui-comp="ui-notification"] > .fui-notification__icon { grid-column: 1; grid-row: 1 / span 2; }
[data-cui-comp="ui-notification"] > .fui-notification__title { grid-column: 2; grid-row: 1; }
[data-cui-comp="ui-notification"] > .fui-notification__body { grid-column: 2; grid-row: 2; }
[data-cui-comp="ui-notification"] > .fui-notification__dismiss { grid-column: 3; grid-row: 1 / span 2; }
[data-cui-comp="ui-notification"]:has(> .fui-notification__action:not([hidden])) { grid-template-columns: auto 1fr auto auto; }
[data-cui-comp="ui-notification"] > .fui-notification__action { grid-column: 3; grid-row: 1 / span 2; }
[data-cui-comp="ui-notification"]:has(> .fui-notification__action:not([hidden])) > .fui-notification__dismiss { grid-column: 4; }
[data-cui-comp="ui-notification"] .fui-notification__action { position: relative; align-self: center; padding: var(--spacing-xs, 2px) var(--spacing-md, 8px); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-md, 8px); background: var(--color-surface, #FFFFFF); font: inherit; font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); line-height: var(--leading-normal, 1.5); color: var(--color-text, #09090B); cursor: pointer; }
[data-cui-comp="ui-notification"] .fui-notification__action::after { content: ""; position: absolute; inset-block-start: 50%; left: 50%; inline-size: max(100%, var(--spacing-touch-target, 44px)); block-size: var(--spacing-touch-target, 44px); transform: translate(-50%, -50%); }
[data-cui-comp="ui-notification"] .fui-notification__action:hover { background: var(--color-surface-soft, #F4F4F5); }
[data-cui-comp="ui-notification"] .fui-notification__title { font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-semibold); color: var(--color-text, #09090B); }
[data-cui-comp="ui-notification"] .fui-notification__body { margin: 0; font-size: var(--text-sm, 0.875rem); color: var(--color-text-muted, #52525B); }
[data-cui-comp="ui-notification"] .fui-notification__dismiss { position: relative; align-self: start; display: inline-flex; align-items: center; justify-content: center; inline-size: var(--ui-notification-dismiss-size, 1.75rem); block-size: var(--ui-notification-dismiss-size, 1.75rem); margin-block: calc(var(--spacing-sm, 4px) * -1); padding: 0; border: 0; border-radius: var(--radii-md, 8px); background: transparent; font: inherit; font-size: var(--text-lg, 1.125rem); line-height: 1; color: var(--color-text-muted, #52525B); text-decoration: none; cursor: pointer; }
[data-cui-comp="ui-notification"] .fui-notification__dismiss::after { content: ""; position: absolute; inset-block-start: 50%; left: 50%; inline-size: var(--spacing-touch-target, 44px); block-size: var(--spacing-touch-target, 44px); transform: translate(-50%, -50%); }
[data-cui-comp="ui-notification"] .fui-notification__dismiss:hover { background: var(--color-surface-soft, #F4F4F5); color: var(--color-text, #09090B); text-decoration: none; }
[data-cui-comp="ui-notification"].fui-notification--success { --ui-notification-tone: var(--color-success, #166534); }
[data-cui-comp="ui-notification"].fui-notification--warning { --ui-notification-tone: var(--color-warning, #854D0E); }
[data-cui-comp="ui-notification"].fui-notification--danger { --ui-notification-tone: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-notification"].fui-notification--info { --ui-notification-tone: var(--color-info, #1D4ED8); }
[data-cui-comp="ui-notification"].fui-notification--neutral { --ui-notification-tone: var(--color-text-muted, #52525B); }
:where([data-cui-comp="ui-notification"]).fui-notification--floating { position: fixed; max-inline-size: min(var(--ui-notification-max-width, 28rem), calc(100% - var(--fui-safe-inline-start, 0px) - var(--fui-safe-inline-end, 0px) - 2 * var(--spacing-lg, 16px))); z-index: var(--z-toast, 500); box-shadow: var(--shadow-lg); animation: ui-notification-slide-in var(--duration-toast-enter, 220ms) var(--easing-ease-out, ease-out); }
:where([data-cui-comp="ui-notification"]).fui-notification--at-top-right, :where([data-cui-comp="ui-notification"]).fui-notification--at-top-left { inset-block-start: calc(var(--spacing-lg, 16px) + var(--fui-safe-block-start, 0px)); }
:where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-right, :where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-left { inset-block-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-block-end, 0px)); }
:where([data-cui-comp="ui-notification"]).fui-notification--at-top-right, :where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-right { inset-inline-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-inline-end, 0px)); }
:where([data-cui-comp="ui-notification"]).fui-notification--at-top-left, :where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-left { inset-inline-start: calc(var(--spacing-lg, 16px) + var(--fui-safe-inline-start, 0px)); }
@keyframes ui-notification-slide-in {
  from { opacity: 0; transform: translateY(-12px); }
}
:where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-right, :where([data-cui-comp="ui-notification"]).fui-notification--at-bottom-left { animation-name: ui-notification-slide-in-up; }
@keyframes ui-notification-slide-in-up {
  from { opacity: 0; transform: translateY(12px); }
}
` + cssReducedMotion(`:where([data-cui-comp="ui-notification"]).fui-notification--floating { animation: none; }`) + customStatusCSS("ui-notification", "fui-notification", t)
}

func inlineScrollEdgesCSS(selector string) string {
	return `
@supports (animation-timeline: scroll(self inline)) {
  @media (forced-colors: none) {
    ` + selector + ` { --fui-scroll-fade-direction: to right; mask-image: linear-gradient(var(--fui-scroll-fade-direction), transparent, black var(--fui-scroll-fade-start, 0px), black calc(100% - var(--fui-scroll-fade-end, 0px)), transparent); animation: fui-inline-scroll-edges auto linear both; animation-timeline: scroll(self inline); }
    ` + selector + `:dir(rtl) { --fui-scroll-fade-direction: to left; }
    ` + selector + `:is(:focus-visible, :has(:focus-visible)) { mask-image: none; }
  }
}
@keyframes fui-inline-scroll-edges {
  from { --fui-scroll-fade-start: 0px; --fui-scroll-fade-end: var(--spacing-lg, 16px); }
  1%, 99% { --fui-scroll-fade-start: var(--spacing-lg, 16px); --fui-scroll-fade-end: var(--spacing-lg, 16px); }
  to { --fui-scroll-fade-start: var(--spacing-lg, 16px); --fui-scroll-fade-end: 0px; }
}`
}
