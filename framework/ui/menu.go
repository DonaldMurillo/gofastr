package ui

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// MenuPosition is the trigger corner the panel anchors to; empty is MenuBottomStart.
type MenuPosition string

const (
	MenuBottomStart MenuPosition = "bottom-start"
	MenuBottomEnd   MenuPosition = "bottom-end"
	MenuTopStart    MenuPosition = "top-start"
	MenuTopEnd      MenuPosition = "top-end"
)

// MenuItem is one row in a Menu; Href wins over RPC, and the other row kinds panic when mixed.
type MenuItem struct {
	// Label is the row's text. Required unless Separator.
	Label string
	// Href makes the row a link.
	Href string
	// RPC and RPCMethod make the row call a server handler.
	RPC, RPCMethod string
	// Confirm asks before the RPC fires; inert without RPC.
	Confirm string
	// Icon is drawn before Label.
	Icon render.HTML
	// Danger tints a destructive row.
	Danger bool
	// Disabled greys the row and takes it out of keyboard navigation.
	Disabled bool
	// Separator renders a divider; every other field is ignored.
	Separator bool
	// ID is the row's id; the caller keeps it unique.
	ID string
	// Radio makes the row a menuitemradio in the menu-wide group of that name.
	Radio string
	// Check makes the row a menuitemcheckbox whose state is the server's.
	Check bool
	// Checked sets aria-checked on a Radio or Check row.
	Checked bool
	// Action makes the row a form submission (see MenuAction).
	Action *MenuAction
	// Children nest a submenu behind the row, which is then only a disclosure.
	Children []MenuItem
	// Do makes the row a button carrying a built RPC with its effects and toasts.
	Do *interactive.Action
	// Copy makes the row copy another element's text, as CopyButton does.
	Copy *MenuCopy
	// Class appends to the row's class list.
	Class string
	// ExtraAttrs land on the row; class, id, data-cui-* and the menuitem contract are dropped.
	ExtraAttrs map[string]string
}

// MenuCopy is MenuItem's copy row: the Target element's id and an optional Toast title.
type MenuCopy = headless.MenuCopy

// MenuAction is MenuItem's form row; with no Fields it panics unless Unsafe, CSRF being the caller's.
type MenuAction struct {
	// Path is the form's action URL.
	Path string
	// Method defaults to POST.
	Method string
	// Fields are the hidden inputs, the CSRF token first.
	Fields map[string]string
	// Unsafe accepts an Action with no Fields.
	Unsafe bool
}

// MenuConfig describes a dropdown menu.
type MenuConfig struct {
	// ID pairs the trigger with the panel; empty derives one.
	ID string
	// Label is the trigger's text, or its accessible name.
	Label string
	// TriggerHTML replaces Label with inline HTML.
	TriggerHTML render.HTML
	// Icon names a registered icon drawn before Label.
	Icon string
	// IconOnly draws the trigger as the "more" glyph named by Label, unless another trigger is set.
	IconOnly bool
	// Avatar draws the trigger as that avatar alone, named by Label.
	Avatar *AvatarConfig
	// TriggerElement is the caller's own button the runtime makes the controller; it never navigates.
	TriggerElement render.HTML
	// Items are the rows. Required.
	Items []MenuItem
	// Position anchors the panel relative to the trigger.
	Position MenuPosition
	// LazyPanel keeps the rows out of the live DOM until the first open (empty without script).
	LazyPanel bool
	// TriggerClass and PanelClass append to those elements' classes.
	TriggerClass string
	PanelClass   string
	// ExtraAttrs land on the root; class, id and the menu wiring are dropped.
	ExtraAttrs html.Attrs
}

var menuStyle = registry.LazyStyle{Name: "ui-menu", CSS: menuCSS}

// Menu renders a trigger and its role=menu panel through headless.Menu.
func Menu(cfg MenuConfig) render.HTML {
	items := make([]headless.MenuItem, len(cfg.Items))
	for i, it := range cfg.Items {
		items[i] = headlessMenuItem(it)
		children := make([]headless.MenuItem, len(it.Children))
		for j, c := range it.Children {
			children[j] = headlessMenuItem(c)
		}
		items[i].Children = children
	}
	classes := headless.Classes{
		headless.PartRoot:        "fui-menu",
		headless.PartSummary:     "fui-menu__trigger",
		headless.PartMenuCaret:   "fui-menu__caret",
		headless.PartPanel:       "fui-menu__panel",
		headless.PartMenuItem:    "fui-menu__item",
		headless.PartIcon:        "fui-menu__icon",
		headless.PartText:        "fui-menu__label",
		headless.PartDividerLine: "fui-menu__sep",
		headless.PartMenuSubmenu: "fui-menu__sub",
		headless.PartMenuForm:    "fui-menu__form",
	}
	for _, pos := range []string{"bottom-start", "bottom-end", "top-start", "top-end"} {
		classes[headless.Part("root--"+pos)] = "fui-menu--" + pos
	}
	for _, v := range []string{"danger", "disabled", "hassub"} {
		classes[headless.Part("menu-item--"+v)] = "fui-menu__item--" + v
	}
	classes[headless.Part("panel--sub")] = "fui-menu__panel--sub"
	if cfg.TriggerClass != "" {
		classes[headless.PartSummary] += " " + cfg.TriggerClass
	}
	if cfg.PanelClass != "" {
		classes[headless.PartPanel] += " " + cfg.PanelClass
	}
	trigger := cfg.TriggerHTML
	if cfg.Icon != "" {
		if trigger != "" || cfg.TriggerElement != "" || cfg.IconOnly || cfg.Avatar != nil {
			panic("ui: Menu Icon dresses the Label trigger; drop TriggerHTML, TriggerElement, IconOnly and Avatar")
		}
		if !IconRegistered(cfg.Icon) {
			panic("ui: Menu Icon " + strconv.Quote(cfg.Icon) + " is not a registered icon")
		}
		trigger = headless.Own(render.Join(
			Icon(cfg.Icon, IconConfig{Size: "16"}),
			html.Span(html.TextConfig{}, render.Text(cfg.Label)),
		))
	}
	if cfg.Avatar != nil {
		if trigger != "" || cfg.TriggerElement != "" || cfg.IconOnly {
			panic("ui: Menu Avatar draws the trigger; drop TriggerHTML, TriggerElement and IconOnly")
		}
		classes[headless.PartSummary] += " fui-menu__trigger--avatar"
		trigger = headless.Own(render.Join(
			Avatar(*cfg.Avatar),
			html.Span(html.TextConfig{Class: "fui-visually-hidden"}, render.Text(cfg.Label)),
		))
	}
	if cfg.IconOnly && trigger == "" && cfg.TriggerElement == "" {
		classes[headless.PartSummary] += " fui-menu__trigger--icon"
		trigger = headless.Own(render.Join(
			Icon("more", IconConfig{Size: "18", ExtraAttrs: html.Attrs{"aria-hidden": "true"}}),
			html.Span(html.TextConfig{Class: "fui-visually-hidden"}, render.Text(cfg.Label)),
		))
	}
	out := headless.Menu(headless.MenuProps{
		ID:             cfg.ID,
		Label:          cfg.Label,
		TriggerHTML:    trigger,
		TriggerElement: cfg.TriggerElement,
		Items:          items,
		Position:       string(cfg.Position),
		LazyPanel:      cfg.LazyPanel,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs),
	}, classes)
	return menuStyle.WrapHTML(out)
}

func headlessMenuItem(it MenuItem) headless.MenuItem {
	extras := headless.Safe(it.ExtraAttrs)
	if it.Class != "" {
		extras["class"] = it.Class
	}
	var action *headless.MenuAction
	if it.Action != nil {
		action = &headless.MenuAction{
			Path:   it.Action.Path,
			Method: it.Action.Method,
			Fields: it.Action.Fields,
			Unsafe: it.Action.Unsafe,
		}
	}
	var rpcAttrs map[string]string
	if it.Do != nil {
		rpcAttrs = it.Do.Attrs()
	}
	return headless.MenuItem{
		Label:      it.Label,
		Href:       it.Href,
		RPC:        it.RPC,
		RPCMethod:  it.RPCMethod,
		RPCAttrs:   rpcAttrs,
		Copy:       it.Copy,
		Confirm:    it.Confirm,
		Icon:       it.Icon,
		Danger:     it.Danger,
		Disabled:   it.Disabled,
		Separator:  it.Separator,
		ID:         it.ID,
		Radio:      it.Radio,
		Check:      it.Check,
		Checked:    it.Checked,
		Action:     action,
		ExtraAttrs: extras,
	}
}

func menuCSS(th style.Theme) string {
	return staticCSS("menu.css") + style.BelowMD(th) + staticCSS("menu_2.css")
}
