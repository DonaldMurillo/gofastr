package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Menu roles the shell recognizes.
const (
	RoleQuit      = "quit"
	RoleAbout     = "about"
	RoleSeparator = "separator"
	RoleSettings  = "settings"
	RoleShow      = "show"
)

// Menu is the top-level item list.
type Menu struct {
	Items []MenuItem
}

// MenuItem is one menu row.
type MenuItem struct {
	ID string
	// Title is the displayed label, in the OS language the shell reads.
	Title i18n.Phrase
	// Key is an accelerator such as "cmd+n"; it needs a cmd, ctrl or alt modifier.
	Key  string
	Role string
	// Navigate is a same-origin absolute path; exclusive with Handler.
	Navigate string
	// Handler runs on a goroutine with a 30 s context.
	Handler func(ctx context.Context) error
	// Checked draws a check mark beside the row (macOS; other shells ignore it). It is fixed when New runs.
	Checked  bool
	Children []MenuItem
}

func validateMenu(m *Menu) (*Menu, error) {
	if m == nil {
		return nil, nil
	}
	out := &Menu{}
	seen := make(map[string]bool)
	var assign func(items []MenuItem) ([]MenuItem, error)
	assign = func(items []MenuItem) ([]MenuItem, error) {
		cp := make([]MenuItem, 0, len(items))
		for _, it := range items {
			c := it
			c.Children = nil
			if it.Navigate != "" && it.Handler != nil {
				return nil, fmt.Errorf("desktop: menu item %q declares both Navigate and Handler; pick one", it.displayID())
			}
			if it.Navigate != "" && !validNavigatePath(it.Navigate) {
				return nil, fmt.Errorf("desktop: menu item %q: Navigate %q must be a same-origin absolute path (leading /, no scheme, no //, no control characters, no .. segments)", it.displayID(), it.Navigate)
			}
			if it.Role != "" && it.Role != RoleQuit && it.Role != RoleAbout && it.Role != RoleSeparator &&
				it.Role != RoleSettings && it.Role != RoleShow {
				return nil, fmt.Errorf("desktop: menu item %q: unknown role %q (want %q, %q, %q, %q, or %q)",
					it.displayID(), it.Role, RoleQuit, RoleAbout, RoleSeparator, RoleSettings, RoleShow)
			}
			if it.Role == RoleSeparator && (it.Navigate != "" || it.Handler != nil) {
				return nil, fmt.Errorf("desktop: menu item %q: a separator cannot Navigate or Handler", it.displayID())
			}
			if it.Key != "" && !validMenuKey(it.Key) {
				return nil, fmt.Errorf("desktop: menu item %q: Key %q must be modifiers then one key with at least one of cmd/ctrl/alt (\"cmd+n\", \"ctrl+shift+t\"): a bare or shift-only key fires on plain typing, so the page never receives it", it.displayID(), it.Key)
			}
			if len(it.Children) > 0 {
				kids, err := assign(it.Children)
				if err != nil {
					return nil, err
				}
				c.Children = kids
			}
			cp = append(cp, c)
		}
		return cp, nil
	}
	var err error
	if out.Items, err = assign(m.Items); err != nil {
		return nil, err
	}
	var n int
	var walk func(items *[]MenuItem)
	walk = func(items *[]MenuItem) {
		for i := range *items {
			n++
			if (*items)[i].ID == "" {
				(*items)[i].ID = fmt.Sprintf("m%d", n)
			}
			if len((*items)[i].Children) > 0 {
				walk(&(*items)[i].Children)
			}
		}
	}
	walk(&out.Items)
	var check func(items []MenuItem) error
	check = func(items []MenuItem) error {
		for _, it := range items {
			if seen[it.ID] {
				return fmt.Errorf("desktop: duplicate menu item id %q", it.ID)
			}
			seen[it.ID] = true
			if err := check(it.Children); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(out.Items); err != nil {
		return nil, err
	}
	return out, nil
}

func (it MenuItem) displayID() string {
	if it.ID != "" {
		return it.ID
	}
	if !it.Title.IsZero() {
		return it.Title.English()
	}
	return "<untitled>"
}

func validNavigatePath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	if strings.ContainsAny(p, "\\\r\n\x00\x1b") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	path := p
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	for _, seg := range strings.Split(path, "/") {
		dec, err := url.PathUnescape(seg)
		if err != nil {
			continue
		}
		if dec == "." || dec == ".." || strings.IndexFunc(dec, refusedDecodedRune) >= 0 {
			return false
		}
	}
	return true
}

func refusedDecodedRune(r rune) bool {
	return r == '/' || r == '\\' || r < 0x20 || r == 0x7f || unicode.IsControl(r)
}

func validMenuKey(k string) bool {
	if len(k) > 64 {
		return false
	}
	parts := strings.Split(k, "+")
	if len(parts) < 2 {
		return false
	}
	command := false
	for i, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				return false
			}
		}
		mod, isMod := menuKeyModifier(asciicase.Lower(part))
		if i == len(parts)-1 {
			if isMod {
				return false // modifiers with no key
			}
			continue
		}
		if !isMod {
			return false
		}
		command = command || mod
	}
	return command
}

func menuKeyModifier(tok string) (command, ok bool) {
	switch tok {
	case "cmd", "command", "meta", "ctrl", "control", "alt", "option", "opt":
		return true, true
	case "shift":
		return false, true
	}
	return false, false
}

func (m *Menu) find(id string) (MenuItem, bool) {
	if m == nil {
		return MenuItem{}, false
	}
	var found MenuItem
	var ok bool
	var walk func(items []MenuItem)
	walk = func(items []MenuItem) {
		for _, it := range items {
			if it.ID == id {
				found, ok = it, true
				return
			}
			walk(it.Children)
			if ok {
				return
			}
		}
	}
	walk(m.Items)
	return found, ok
}

const menuHandlerTimeout = 30 * time.Second

func (b *Battery) dispatchMenu(id string) { b.dispatchMenuMode(id, true) }

func (b *Battery) dispatchTrayMenu(id string) { b.dispatchMenuMode(id, false) }

func (b *Battery) dispatchMenuMode(id string, async bool) {
	item, ok := b.menu.find(id)
	if !ok {
		b.logger.Warn("desktop: menu activation for unknown item id", "id", id)
		return
	}
	switch {
	case item.Navigate != "":
		b.navigateFromMenu(id, item.Navigate)
	case item.Handler != nil && async:
		go b.runMenuHandler(id, item.Handler)
	case item.Handler != nil:
		b.runMenuHandler(id, item.Handler)
	}
}

func (b *Battery) navigateFromMenu(id, to string) {
	path, err := json.Marshal(to)
	if err != nil {
		b.logger.Error("desktop: menu navigate path marshal failed", "id", id)
		return
	}
	w, ok := b.Window()
	if !ok {
		b.logger.Warn("desktop: menu navigate before the window opened", "id", id)
		return
	}
	if err := w.Focus(); err != nil {
		b.logger.Warn("desktop: menu navigate could not show the window", "id", id, "error", err)
	}
	if err := w.Eval(b.inAppJS("window.__gofastr.navigate(" + string(path) + ")")); err != nil {
		b.logger.Error("desktop: menu navigate eval failed", "id", id, "error", err)
	}
}

func (b *Battery) runMenuHandler(id string, handler func(context.Context) error) {
	defer func() {
		if v := recover(); v != nil {
			b.logger.Error("desktop: menu handler panicked", "id", id, "panic", textsafe.Recovered(v))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), menuHandlerTimeout)
	defer cancel()
	if err := handler(ctx); err != nil {
		b.logger.Error("desktop: menu handler failed", "id", id, "error", err)
	}
}
