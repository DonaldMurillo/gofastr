package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/internal/textcut"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// maxPanelBody caps an inbound body: panel RPC bodies are a text box and two ids. Past this, the
// request is refused rather than buffered.
const maxPanelBody = 1 << 20

// AgentStateFn returns the JSON-shaped agent state consumed by the
// gear modal. Shape: { current: {name, display}, available: [{name,
// display, installed}, ...], in_flight: bool }. Concretely supplied
// by cmd/kiln (which owns the AdapterStore); kept as a callback so
// the chat package doesn't depend on cmd/kiln. Pass nil to render an
// empty modal (development / tests without an adapter registry).
type AgentStateFn func() any

// MountPanel registers the kiln chat panel as a core-ui/widget on r.
// The widget is a framework-managed FloatingPanel; kiln contributes:
//   - slot HTML for header / log / input (rendered server-side from session)
//   - a 2s /state poll that keeps the chat_html/agent/world signals fresh
//   - RPC handlers for chat send, reset, approve/reject, agent control
//
// agentState is read by the gear modal's agent_list_html signal at
// mount time so the user sees the actual adapter list (claude-code,
// omp, claude-code, pi, codex, ...) instead of a Loading… placeholder. nil → no list.
//
// All bespoke kiln widget plumbing (vanilla JS DOM, hand-rolled CSS,
// per-route HTTP handlers) is replaced by this single declaration.
func MountPanel(r *router.Router, l *live.Live, tools *protocol.Tools, agentState AgentStateFn) {
	pe := &panelEnv{live: l, tools: tools, agentState: agentState}

	// Build slot HTML once per Mount call. The /state poll drives signal
	// updates that re-render the chat log via data-cui-signal="chat_html"
	// (HTML mode); page-structure refresh is kiln/live/reload.go's job.
	def := preset.FloatingPanel("kiln-panel").
		Slot("header", htmlComp{html: pe.headerHTML()}).
		Slot("log", htmlComp{html: pe.logHTMLForCurrent()}).
		Slot("input", htmlComp{html: pe.inputHTML()}).
		Skeleton(pe.skeleton).
		Signal("chat_html", widget.SignalFunc(func() (any, error) {
			return pe.logHTMLForCurrent(), nil
		})).
		Signal("agent", widget.SignalFunc(func() (any, error) {
			return pe.agentLabel(), nil
		})).
		Signal("world_snapshot", widget.SignalFunc(func() (any, error) {
			return pe.worldSnapshotText(), nil
		})).
		Signal("build_status", widget.SignalFunc(func() (any, error) {
			return pe.buildStatusHTML(), nil
		})).
		// All three signals render server-side from the live session /
		// world, so a 2s poll of /state keeps the whole panel fresh,
		// chat log, agent chip, and world-snapshot pill alike. This
		// replaced the per-event widget SSE bindings when those were
		// removed from the builder (reactivity.md: passive freshness
		// polls). Kiln is a localhost dev tool: a 2s poll of an
		// in-memory snapshot costs nothing, and Builder.Poll trusts Go
		// callers below the page-attribute 5s clamp. Page-STRUCTURE
		// world edits (add/delete page/route) are not a panel-signal
		// concern, kiln/live/reload.go's dev-mode client forces the
		// SPA refresh of the current page for those.
		Poll(2*time.Second).
		// RPC: chat send, reset, approve/reject, undo.
		// The /state poll owns log updates (a successful RPC also
		// triggers an immediate re-fetch); the synchronous RPC response
		// is just an ack. Binding chat_html to the response was a
		// footgun: on error (or even on success) the JSON ack got
		// stringified into the log innerHTML.
		RPC("POST", "/kiln/panel/send", sameOriginOnly(http.HandlerFunc(pe.serveSend))).
		RPC("POST", "/kiln/panel/reset", sameOriginOnly(http.HandlerFunc(pe.serveReset))).
		RPC("POST", "/kiln/panel/approve_plan", sameOriginOnly(http.HandlerFunc(pe.serveApprove))).
		RPC("POST", "/kiln/panel/reject_plan", sameOriginOnly(http.HandlerFunc(pe.serveReject))).
		RPC("POST", "/kiln/panel/undo", sameOriginOnly(http.HandlerFunc(pe.serveUndo))).
		Build()

	def.ExtraCSS = widgetCSS // appends panel content CSS after framework chrome
	widget.Mount(r, &def)

	// Hidden Modal: agent-settings, opened by the gear button via
	// data-cui-open="kiln-agent-settings". Loads the same panel CSS
	// (widgetCSS) so .kiln-modal-card, .kiln-modal-title, .kiln-button
	// and friends are styled. Without this the modal renders as
	// transparent floating text, looks like the gear "doesn't work".
	settings := preset.Modal("kiln-agent-settings").
		Hidden().
		DeepLink("modal", "agent-settings").
		Slot("body", htmlComp{html: pe.agentSettingsHTML()}).
		// Server-rendered HTML for the adapter list. The runtime
		// hydrates [data-cui-signal="agent_list_html"][mode="html"]
		// on modal mount, replacing the Loading… placeholder.
		Signal("agent_list_html", widget.SignalFunc(func() (any, error) {
			return pe.agentListHTML(), nil
		})).
		Build()
	settings.ExtraCSS = widgetCSS
	widget.Mount(r, &settings)

	// Hidden Modal: keyboard-shortcuts help.
	help := preset.Modal("kiln-help").
		Hidden().
		DeepLink("modal", "help").
		Slot("body", htmlComp{html: pe.helpHTML()}).
		Build()
	help.ExtraCSS = widgetCSS
	widget.Mount(r, &help)

	// Hidden Modal: reset confirmation, opened by the ↺ button via
	// data-cui-open="kiln-reset-confirm". Reset is destructive
	// (truncates journal + drops DB schema) so a single misclick
	// shouldn't lose work, the modal forces an explicit Confirm.
	resetConfirm := preset.Modal("kiln-reset-confirm").
		Hidden().
		DeepLink("modal", "reset-confirm").
		Slot("body", htmlComp{html: pe.resetConfirmHTML()}).
		Build()
	resetConfirm.ExtraCSS = widgetCSS
	widget.Mount(r, &resetConfirm)

	widget.MountRuntime(r) // idempotent, the framework runtime URL goes here
}

func (pe *panelEnv) helpHTML() string {
	rows := []struct {
		key, what string
	}{
		{"⌘K / Ctrl+K", "focus the chat input"},
		{"Enter", "send the current prompt"},
		{"Shift+Enter", "newline inside the prompt"},
		{"Esc", "clear the input (or close any open modal)"},
		{"Y", "approve the most recent unresolved plan"},
		{"N", "reject the most recent unresolved plan"},
		{"M", "modify the most recent unresolved plan (pre-fills the input)"},
	}
	var b strings.Builder
	b.WriteString(`<div class="kiln-modal">`)
	b.WriteString(`<h2 class="kiln-modal-title">Keyboard shortcuts</h2>`)
	b.WriteString(`<dl class="kiln-help-list">`)
	for _, r := range rows {
		fmt.Fprintf(&b, `<dt><kbd class="kiln-kbd">%s</kbd></dt><dd>%s</dd>`, render.Escape(r.key), render.Escape(r.what))
	}
	b.WriteString(`</dl>`)
	b.WriteString(`<div class="kiln-modal-actions">`)
	b.WriteString(`<button type="button" class="kiln-modal-cancel" data-cui-action="close">Close <kbd class="kiln-kbd">Esc</kbd></button>`)
	b.WriteString(`</div>`)
	b.WriteString(`</div>`)
	return b.String()
}

func (pe *panelEnv) resetConfirmHTML() string {
	return `<div class="kiln-modal">` +
		`<h2 class="kiln-modal-title">Reset session?</h2>` +
		// Live count updates via the world_snapshot signal which
		// refreshes on every world_edit / session_reset.
		`<p class="kiln-modal-sub">Currently live: <strong data-cui-signal="world_snapshot">` + render.Escape(pe.worldSnapshotText()) + `</strong>. Reset wipes the journal, drops the live DB schema, and clears the chat. Anything not frozen is gone.</p>` +
		`<p class="kiln-modal-tip">Snapshot first with <code>kiln freeze --diff</code> in your terminal: emits a review summary you can paste into a commit message before resetting.</p>` +
		`<div class="kiln-modal-actions">` +
		`<button type="button" class="kiln-modal-cancel" data-cui-action="close">Cancel <kbd class="kiln-kbd">Esc</kbd></button>` +
		`<button type="button" class="kiln-modal-apply kiln-modal-danger" data-cui-rpc="/kiln/panel/reset" data-cui-rpc-refresh="kiln-panel" data-cui-rpc-close>Reset</button>` +
		`</div>` +
		`</div>`
}

// agentSettingsHTML is the modal body. The list itself is server-
// rendered via the agent_list_html signal, the runtime hydrates
// the placeholder on widget mount.
//
// Uses kiln-modal-* classes that already have styled rules in
// kiln/chat/style.go (.kiln-modal, the card container, etc.).
func (pe *panelEnv) agentSettingsHTML() string {
	return `<div class="kiln-modal">` +
		`<h2 class="kiln-modal-title">Agent settings</h2>` +
		`<p class="kiln-modal-sub">Pick which CLI agent kiln spawns when you send a message.</p>` +
		`<div class="kiln-modal-body" id="kiln-agent-list" data-cui-signal="agent_list_html" data-cui-signal-mode="html">Loading…</div>` +
		`<div class="kiln-modal-actions">` +
		`<button type="button" class="kiln-modal-cancel" data-cui-action="close">Close <kbd class="kiln-kbd">Esc</kbd></button>` +
		`</div>` +
		`</div>`
}

// agentListHTML renders the adapter list as HTML. Each row is a label
// containing a radio + name + description + installed flag. The
// "current" adapter is checked. Apply happens via the /kiln/panel/agent_select
// RPC bound on the form (see serveAgentSelect).
func (pe *panelEnv) agentListHTML() string {
	if pe.agentState == nil {
		return `<p class="kiln-modal-sub">No agent registry mounted.</p>`
	}
	state, _ := pe.agentState().(map[string]any)
	if state == nil {
		return `<p class="kiln-modal-sub">No agent registry mounted.</p>`
	}
	curName := ""
	if cur, ok := state["current"].(map[string]any); ok {
		curName, _ = cur["name"].(string)
	}
	available, _ := state["available"].([]map[string]any)

	var b strings.Builder
	if inFlight, _ := state["in_flight"].(bool); inFlight {
		b.WriteString(`<p class="kiln-modal-tip">A turn is running. Changing the agent applies to the next turn.</p>`)
	}

	// If zero adapters are installed, prepend an install hint,
	// otherwise the modal looks like a list of broken options.
	anyInstalled := false
	for _, a := range available {
		if installed, _ := a["installed"].(bool); installed {
			anyInstalled = true
			break
		}
	}
	if !anyInstalled && len(available) > 0 {
		b.WriteString(`<p class="kiln-modal-tip">No agent CLIs detected on PATH. Install one to enable chat-driven builds, e.g. ` +
			`install <code>omp</code> (recommended for GLM-5.2), ` +
			`<code>npm i -g @anthropic-ai/claude-code</code>, ` +
			`or <code>npm i -g @openai/codex</code>.</p>`)
	}

	// Form posts directly to /kiln/agent (registered by cmd/kiln).
	// data-cui-rpc-close dismisses the modal on a successful 2xx so
	// the user gets visible feedback that Apply landed. Re-open to
	// see the new "current" mark; the panel header chip refreshes on
	// the next /state poll tick (the RPC also triggers one).
	b.WriteString(`<form class="kiln-adapter-list" data-cui-rpc="/kiln/agent" data-cui-rpc-close>`)

	// "none" sentinel, always present, always installed.
	writeAdapterRow(&b, "none", "(no agent: chat goes to journal but nothing runs)", true, curName == "none" || curName == "")

	for _, a := range available {
		name, _ := a["name"].(string)
		display, _ := a["display"].(string)
		installed, _ := a["installed"].(bool)
		writeAdapterRow(&b, name, display, installed, curName == name)
	}

	b.WriteString(`<div class="kiln-modal-actions">`)
	b.WriteString(`<button type="submit" class="kiln-modal-apply">Apply</button>`)
	b.WriteString(`</div>`)
	b.WriteString(`</form>`)
	return b.String()
}

func writeAdapterRow(b *strings.Builder, name, display string, installed, isCurrent bool) {
	rowClass := "kiln-adapter-row"
	if !installed {
		rowClass += " kiln-adapter-row-disabled"
	}
	fmt.Fprintf(b, `<label class="%s" data-installed="%t">`, rowClass, installed)
	checked := ""
	if isCurrent {
		checked = ` checked`
	}
	disabled := ""
	if !installed {
		disabled = ` disabled`
	}
	fmt.Fprintf(b,
		`<input type="radio" name="name" value="%s" class="kiln-adapter-radio"%s%s>`,
		render.Escape(name), checked, disabled,
	)
	suffix := ""
	if !installed {
		suffix = ": not installed"
	}
	fmt.Fprintf(b,
		`<div class="kiln-adapter-label"><div class="kiln-adapter-name">%s</div><div class="kiln-adapter-display">%s%s</div></div>`,
		render.Escape(name), render.Escape(display), render.Escape(suffix),
	)
	b.WriteString(`</label>`)
}

// skeleton renders the kiln panel chrome with the floating-panel
// classes the existing CSS already targets (.kiln-widget,
// .kiln-panel.kiln-open, etc.). The fui-* classes are added alongside
// so the framework's positioning + bootstrap behavior also applies.
func (pe *panelEnv) skeleton(slots map[string]render.HTML) render.HTML {
	var b strings.Builder
	b.WriteString(`<div class="cui-widget cui-pos-bottom-right kiln-widget kiln-corner-bottom-right" data-cui-widget="kiln-panel">`)
	b.WriteString(`<div id="kiln-build-banner" class="kiln-build-banner" role="status" aria-live="polite">`)
	b.WriteString(`<span class="kiln-build-spinner" aria-hidden="true"></span>`)
	b.WriteString(`<span id="kiln-build-label" data-cui-signal="build_status" data-cui-signal-mode="html" data-cui-flash-on-update data-cui-flash-duration-ms="1500">`)
	b.WriteString(pe.buildStatusHTML())
	b.WriteString(`</span></div>`)
	b.WriteString(`<section class="kiln-panel kiln-open" role="dialog" aria-label="Kiln agent">`)
	if h, ok := slots["header"]; ok {
		b.WriteString(string(h))
	}
	if l, ok := slots["log"]; ok {
		// data-cui-scroll-bottom-on-update=".kiln-log" pushes the inner
		// scrollable list to bottom after each chat_html refresh; the
		// wrap itself has overflow:hidden, so the scroll is on .kiln-log.
		// aria-live="polite" announces new content to screen readers.
		b.WriteString(`<div class="kiln-log-wrap" role="log" aria-live="polite" aria-relevant="additions text" data-cui-signal="chat_html" data-cui-signal-mode="html" data-cui-scroll-bottom-on-update=".kiln-log">`)
		b.WriteString(string(l))
		b.WriteString(`</div>`)
	}
	if inp, ok := slots["input"]; ok {
		b.WriteString(string(inp))
	}
	b.WriteString(`</section></div>`)
	return render.HTML(b.String())
}

// panelEnv carries the live + tools refs into RPC handlers and HTML
// rendering. One per widget mount.
type panelEnv struct {
	live       *live.Live
	tools      *protocol.Tools
	agentState AgentStateFn
}

// htmlComp is a render.HTML-valued Component for slot composition.
type htmlComp struct{ html string }

func (h htmlComp) Render() render.HTML { return render.HTML(h.html) }

// --- HTML rendering --------------------------------------------------

func (pe *panelEnv) headerHTML() string {
	return `<div class="kiln-panel-head">` +
		`<span class="kiln-panel-conn" title="Live connection status" aria-label="Live connection status"></span>` +
		`<span class="kiln-panel-title">Kiln</span>` +
		`<span class="kiln-panel-page">/</span>` +
		// When there's no agent wired, render the chip as a button
		// that opens the gear modal directly, the user has a one-
		// click path to fix it from where they noticed the problem.
		// kiln-panel-agent-none CSS already styles it distinctly.
		(func() string {
			label := pe.agentLabel()
			if label == "no agent" {
				return `<button type="button" class="kiln-panel-agent kiln-panel-agent-none" data-cui-signal="agent" data-cui-flash-on-update data-cui-open="kiln-agent-settings" title="Pick an agent">` + render.Escape(label) + `</button>`
			}
			return `<span class="kiln-panel-agent" data-cui-signal="agent" data-cui-flash-on-update>` + render.Escape(label) + `</span>`
		})() +
		`<a class="kiln-panel-snapshot" data-cui-signal="world_snapshot" data-cui-flash-on-update href="/kiln/world" target="_blank" rel="noopener" title="` + render.Escape(pe.worldSnapshotTooltip()) + `">` + render.Escape(pe.worldSnapshotText()) + `</a>` +
		`<button type="button" class="kiln-panel-help" title="Keyboard shortcuts (?)" data-cui-open="kiln-help" data-hui-shortcut-click="?" aria-keyshortcuts="?">?</button>` +
		`<span data-hui-copy="" data-hui-copy-target="kiln-log"><button type="button" class="kiln-panel-copy" title="Copy transcript to clipboard">⎘</button></span>` +
		`<button type="button" class="kiln-panel-stop" title="Cancel running turn" data-cui-rpc="/kiln/agent/cancel" data-cui-rpc-method="POST">■</button>` +
		`<button type="button" class="kiln-panel-config" title="Agent settings" data-cui-open="kiln-agent-settings">⚙</button>` +
		`<button type="button" id="kiln-reset" class="kiln-panel-reset" title="Reset session" data-cui-open="kiln-reset-confirm">↺</button>` +
		`<button type="button" class="kiln-panel-close" data-cui-action="close" aria-label="Close">×</button>` +
		`</div>`
}

// worldSnapshotText returns a glanceable summary of the live world:
// "3 entities · 1 page · 2 routes · 5 hooks". Singular forms collapse
// (1 entity, not 1 entities). Empty world returns "empty world" so
// the pill is never blank.
func (pe *panelEnv) worldSnapshotText() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = worldSnapshotTextLocked(sess.World) })
	return out
}

// buildStatusHTML changes whenever a world edit is journaled. Binding it to
// the top-of-page status banner lets the shared widget runtime flash visible
// feedback even when the panel itself is collapsed. The hidden timestamp makes
// consecutive edits of the same kind distinct without leaking noise into UI.
func (pe *panelEnv) buildStatusHTML() string {
	entries, err := pe.live.Journal().Read()
	if err != nil {
		return "agent is building…"
	}
	for _, entrie := range slices.Backward(entries) {
		if entrie.Kind == journal.KindWorldEdit {
			return "applying " + render.Escape(string(entrie.Op)) + "…" +
				`<span class="kiln-build-revision" aria-hidden="true">` +
				render.Escape(entrie.Timestamp.Format(time.RFC3339Nano)) + `</span>`
		}
	}
	return "agent is building…"
}

// worldSnapshotTextLocked is the body of worldSnapshotText, run under
// Live.ReadSession's held read lock. It must not let the *world.World
// (or anything reachable from it: Entities, Pages, …) escape, only
// the rendered string leaves the closure.
func worldSnapshotTextLocked(w *world.World) string {
	if w == nil {
		return "empty world"
	}
	parts := []string{}
	if n := len(w.Entities); n > 0 {
		base := pluralize(n, "entity", "entities")
		if n <= 4 {
			names := make([]string, 0, n)
			for k := range w.Entities {
				names = append(names, k)
			}
			slices.Sort(names)
			base += " (" + strings.Join(names, ", ") + ")"
		}
		parts = append(parts, base)
	}
	if n := len(w.Pages); n > 0 {
		parts = append(parts, pluralize(n, "page", "pages"))
	}
	if n := len(w.Routes); n > 0 {
		parts = append(parts, pluralize(n, "route", "routes"))
	}
	if n := len(w.Hooks); n > 0 {
		parts = append(parts, pluralize(n, "hook", "hooks"))
	}
	if len(parts) == 0 {
		return "empty world"
	}
	return strings.Join(parts, " · ")
}

// worldSnapshotTooltip is the longer-form world summary shown on
// hover of the snapshot pill, always lists every entity by name
// regardless of count, so even sprawling worlds reveal their full
// contents without opening /kiln/world.
func (pe *panelEnv) worldSnapshotTooltip() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = worldSnapshotTooltipLocked(sess.World) })
	return out
}

// worldSnapshotTooltipLocked is the body of worldSnapshotTooltip, run
// under Live.ReadSession's held read lock. Must not let *world.World
// escape, only the rendered string.
func worldSnapshotTooltipLocked(w *world.World) string {
	if w == nil || (len(w.Entities) == 0 && len(w.Pages) == 0 && len(w.Routes) == 0 && len(w.Hooks) == 0) {
		return "Empty world: open /kiln/world for the IR"
	}
	var b strings.Builder
	if n := len(w.Entities); n > 0 {
		names := make([]string, 0, n)
		for k := range w.Entities {
			names = append(names, k)
		}
		slices.Sort(names)
		fmt.Fprintf(&b, "Entities (%d): %s\n", n, strings.Join(names, ", "))
	}
	if n := len(w.Pages); n > 0 {
		paths := make([]string, 0, n)
		for k := range w.Pages {
			paths = append(paths, k)
		}
		slices.Sort(paths)
		fmt.Fprintf(&b, "Pages (%d): %s\n", n, strings.Join(paths, ", "))
	}
	if n := len(w.Routes); n > 0 {
		fmt.Fprintf(&b, "Routes: %d\n", n)
	}
	if n := len(w.Hooks); n > 0 {
		fmt.Fprintf(&b, "Hooks: %d\n", n)
	}
	b.WriteString("Click to open /kiln/world (JSON)")
	return b.String()
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

// agentLabel returns the current adapter name for the header chip:
// the adapter Name (e.g. "claude-code", "pi", "custom"), or "no
// agent" when none is wired. Read from the AgentStateFn so the
// truth lives in cmd/kiln (AdapterStore) without panel knowing.
func (pe *panelEnv) agentLabel() string {
	if pe.agentState == nil {
		return "no agent"
	}
	state, _ := pe.agentState().(map[string]any)
	if state == nil {
		return "no agent"
	}
	cur, _ := state["current"].(map[string]any)
	if cur == nil {
		return "no agent"
	}
	name, _ := cur["name"].(string)
	if name == "" || name == "none" {
		return "no agent"
	}
	return name
}

// lastUserMessageMillisLocked returns the UnixMillis timestamp of the
// most recent user chat event, or 0. Run under Live.ReadSession, the
// chat slice is session-reachable and must not escape.
func lastUserMessageMillisLocked(chat []journal.ChatEvent) int64 {
	for _, c := range slices.Backward(chat) {
		if c.Kind == journal.KindChatUser {
			return c.Timestamp.UnixMilli()
		}
	}
	return 0
}

// quickstartExamplesLocked picks 3 prompts tailored to the current world
// state. Empty world → first-time onboarding suggestions. Once an
// entity exists → suggest building on it (page, hook, relation).
// Returns nil when the world is rich enough that suggestions would
// just be noise (any chat history triggers an empty list upstream).
// Run under Live.ReadSession, *world.World must not escape.
func quickstartExamplesLocked(w *world.World) []string {
	if w == nil || len(w.Entities) == 0 {
		return []string{
			"add an entity called notes with title (string) and body (text)",
			"build me a small blog: posts and authors with a one-to-many relation",
			"add a page at /dashboard listing all entities with row counts",
		}
	}
	// Pick the first entity (sorted) to anchor world-aware suggestions.
	names := make([]string, 0, len(w.Entities))
	for k := range w.Entities {
		names = append(names, k)
	}
	slices.Sort(names)
	first := names[0]

	suggestions := []string{
		fmt.Sprintf("add a page at /%s listing all rows with edit links", first),
		fmt.Sprintf("add a before_create hook on %s that validates required fields", first),
	}
	if len(w.Entities) > 1 {
		suggestions = append(suggestions,
			fmt.Sprintf("add a relation between %s and %s", names[0], names[1]),
		)
	} else {
		suggestions = append(suggestions,
			fmt.Sprintf("add a related entity to %s, like comments or tags", first),
		)
	}
	return suggestions
}

// toolCountsLocked returns (totalCalls, pendingCalls) in the current
// turn. Pending = tool_call without a matching tool_result yet. Drives
// the 'N tools (M done · K running)' split in the in-flight indicator.
// Run under Live.ReadSession, the chat slice must not escape.
func toolCountsLocked(chat []journal.ChatEvent) (calls, pending int) {
	lastUser := -1
	for i, c := range slices.Backward(chat) {
		if c.Kind == journal.KindChatUser {
			lastUser = i
			break
		}
	}
	resolved := map[string]bool{}
	for i := lastUser + 1; i < len(chat); i++ {
		if chat[i].Kind == journal.KindToolResult && chat[i].Result != nil {
			resolved[chat[i].Result.CallID] = true
		}
	}
	for i := lastUser + 1; i < len(chat); i++ {
		if chat[i].Kind == journal.KindToolCall && chat[i].Call != nil {
			calls++
			if !resolved[chat[i].Call.CallID] {
				pending++
			}
		}
	}
	return
}

func (pe *panelEnv) inputHTML() string {
	return `<form class="kiln-form" data-cui-rpc="/kiln/panel/send" data-cui-rpc-reset data-cui-disable-when-invalid data-cui-submit-on-enter>` +
		`<textarea class="kiln-input" name="text" placeholder="Tell the agent what to build…  (⌘K to focus · Enter to send · Esc to clear)" rows="2" autocomplete="off" required data-cui-autogrow data-hui-shortcut-focus="Mod+k" data-cui-clear-on-esc data-cui-persist-storage="kiln-input-draft"></textarea>` +
		`<button class="kiln-send" type="submit" aria-keyshortcuts="Enter">Send <kbd class="kiln-kbd">⏎</kbd></button>` +
		`<span class="kiln-input-charcount" data-cui-charcount-source=".kiln-input" aria-hidden="true"></span>` +
		`</form>`
}

// logHTMLForCurrent returns the chat log + plan cards + world_edit
// rows as HTML, ready for innerHTML insertion via the chat_html
// signal. Walks the journal so world_edits surface as synthetic
// system rows (".kiln-msg-tool") even when no tool_call envelope
// was journaled (in-process tools.X() calls fire world_edit only).
//
// First-run UX: when nothing has happened yet (empty chat + empty
// world + no plans) we render a quick-start tray with example
// prompts so users have a click-path forward instead of an empty
// box. The buttons set the textarea value via a tiny on-page hook
// (data-cui-fill-input) and focus it.
func (pe *panelEnv) logHTMLForCurrent() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = pe.logHTMLForCurrentLocked(sess) })
	return out
}

// logHTMLForCurrentLocked is the body of logHTMLForCurrent, run under
// Live.ReadSession's held read lock. It reads sess.Chat / sess.Plans
// and the journal directly; the composed sub-reads (quickstart tray,
// in-flight thinking row) use their *Locked forms taking the already-
// locked data, NOT the panelEnv wrapper methods. Go's RWMutex is not
// reentrant, so calling pe.quickstartExamples() / pe.thinkingRowHTML()
// (each of which would re-RLock) from inside this closure would
// deadlock against a pending Live.Apply writer. The session pointer
// and everything reachable from it (World, Chat, Plans) must not
// escape; only the rendered HTML string does.
func (pe *panelEnv) logHTMLForCurrentLocked(sess *journal.Session) string {
	var b strings.Builder

	if len(sess.Chat) == 0 && len(sess.Plans) == 0 {
		examples := quickstartExamplesLocked(sess.World)
		if len(examples) > 0 {
			b.WriteString(`<div class="kiln-quickstart">`)
			b.WriteString(`<div class="kiln-quickstart-label">try one of these:</div>`)
			for _, ex := range examples {
				fmt.Fprintf(&b, `<button type="button" class="kiln-quickstart-btn" data-cui-fill-input=".kiln-input">%s</button>`, render.Escape(ex))
			}
			b.WriteString(`</div>`)
		}
	}

	b.WriteString(`<ol class="kiln-log" id="kiln-log">`)

	type item struct {
		ts      time.Time
		kind    string // "chat" | "plan" | "world_edit"
		chat    *journal.ChatEvent
		plan    *journal.Plan
		op      journal.Op
		payload json.RawMessage
	}
	items := make([]item, 0, len(sess.Chat)+len(sess.Plans))
	// Index tool_results by their call_id so each tool_call row can
	// annotate elapsed time and the matching tool_result row can
	// echo the tool name.
	resultByCall := map[string]*journal.ChatEvent{}
	callByID := map[string]*journal.ChatEvent{}
	for i := range sess.Chat {
		e := sess.Chat[i]
		items = append(items, item{ts: e.Timestamp, kind: "chat", chat: &e})
		if e.Call != nil {
			callByID[e.Call.CallID] = &e
		}
		if e.Result != nil {
			resultByCall[e.Result.CallID] = &e
		}
	}
	for _, p := range sess.Plans {
		//gofastr:allow(mapwriter) items is sorted by timestamp right below with an insertion sort
		items = append(items, item{ts: p.ProposedAt, kind: "plan", plan: p})
	}
	// Pull world_edit entries from the journal so add_entity / add_page
	// etc. show as "✦ <op>" rows even when no tool_call envelope exists.
	if entries, err := pe.live.Journal().Read(); err == nil {
		for _, e := range entries {
			if e.Kind == journal.KindWorldEdit {
				items = append(items, item{ts: e.Timestamp, kind: "world_edit", op: e.Op, payload: e.Payload})
			}
		}
	}
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].ts.Before(items[j-1].ts); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}

	// Find the most recent unresolved plan id; its Approve/Reject
	// buttons get Y/N keyboard shortcuts.
	var latestUnresolvedID string
	var latestUnresolvedAt time.Time
	for _, it := range items {
		if it.kind != "plan" || it.plan == nil {
			continue
		}
		if it.plan.Approved || it.plan.Rejected {
			continue
		}
		if it.plan.ProposedAt.After(latestUnresolvedAt) {
			latestUnresolvedAt = it.plan.ProposedAt
			latestUnresolvedID = it.plan.PlanID
		}
	}

	prevWasUser := false
	for i, it := range items {
		// Insert a turn divider when a new user message starts a
		// new turn (skip the very first row to avoid a leading line).
		if i > 0 && it.kind == "chat" && it.chat != nil && it.chat.Kind == journal.KindChatUser && !prevWasUser {
			b.WriteString(`<li class="kiln-turn-divider" aria-hidden="true"></li>`)
		}
		switch it.kind {
		case "chat":
			renderChatEvent(&b, it.chat, resultByCall, callByID)
		case "plan":
			renderPlanCard(&b, it.plan, it.plan.PlanID == latestUnresolvedID)
		case "world_edit":
			fmt.Fprintf(&b, `<li class="kiln-msg kiln-msg-tool" data-tool="%s">✦ %s %s</li>`,
				render.Escape(string(it.op)), render.Escape(string(it.op)), render.Escape(summarizeWorldEdit(it.payload)))
		}
		prevWasUser = it.kind == "chat" && it.chat != nil && it.chat.Kind == journal.KindChatUser
	}
	// Typing-bubble: render an in-flight indicator as the last list
	// item when an agent turn is running. Auto-scroll-on-update
	// already pins the view to the bottom so this is naturally
	// visible. Hidden the moment the turn ends (signal re-renders
	// chat_html on agent_turn_ended). Reads happen via the *Locked
	// cores on sess.Chat so no nested read lock is taken.
	if pe.isInFlight() {
		calls, pending := toolCountsLocked(sess.Chat)
		b.WriteString(thinkingRowHTMLLocked(calls, pending, lastUserMessageMillisLocked(sess.Chat)))
	}
	b.WriteString(`</ol>`)
	return b.String()
}

// thinkingRowHTMLLocked renders the in-flight 'typing bubble': a single
// kiln-msg-assistant-style row with the existing .kiln-thinking
// indicator inside (animated dots), the per-turn elapsed-time
// ticker, and the live tool counter. Lives at the bottom of the
// chat log so it reads as 'the agent is composing the next reply'.
//
// Pure renderer: the caller computes calls/pending/startMs under the
// Live read lock (via toolCountsLocked / lastUserMessageMillisLocked)
// so this function never touches the session itself.
func thinkingRowHTMLLocked(calls, pending int, startMs int64) string {
	parts := []string{`agent thinking`}
	if startMs > 0 {
		parts = append(parts, fmt.Sprintf(`<span data-cui-tick-elapsed="%d">…</span>`, startMs))
	}
	if calls > 0 {
		label := pluralize(calls, "tool", "tools")
		if pending > 0 {
			done := calls - pending
			label += fmt.Sprintf(` (%d done · %d running)`, done, pending)
		}
		parts = append(parts, label)
	}
	return `<li class="kiln-msg kiln-msg-assistant kiln-msg-thinking" role="status" aria-live="polite">` +
		`<span class="kiln-thinking">` +
		strings.Join(parts, ` · `) +
		`<span class="kiln-thinking-dots">…</span>` +
		`</span></li>`
}

// isInFlight reads the AgentStateFn's in_flight bit (same source as
// the prior header indicator, just consumed by the chat-log
// renderer now).
func (pe *panelEnv) isInFlight() bool {
	if pe.agentState == nil {
		return false
	}
	state, _ := pe.agentState().(map[string]any)
	if state == nil {
		return false
	}
	v, _ := state["in_flight"].(bool)
	return v
}

func renderChatEvent(b *strings.Builder, e *journal.ChatEvent, resultByCall, callByID map[string]*journal.ChatEvent) {
	if e.Message != nil {
		role := "user"
		if e.Kind == journal.KindChatAssistant {
			role = "assistant"
		}
		page, body := splitPagePrefix(e.Message.Text)
		var pageChip string
		if page != "" {
			pageChip = fmt.Sprintf(`<span class="kiln-msg-page">%s</span>`, render.Escape(page))
		}
		fmt.Fprintf(b, `<li class="kiln-msg kiln-msg-%s" title="%s">%s%s</li>`,
			role, render.Escape(formatRowTime(e.Timestamp)), pageChip, render.Escape(body))
		return
	}
	if e.Call != nil {
		// Pair with the matching tool_result for elapsed time + status.
		// Pending (no result yet) is shown as "(running…)" so users
		// see the in-flight state instead of a silent "→".
		var suffix string
		if r, ok := resultByCall[e.Call.CallID]; ok {
			d := r.Timestamp.Sub(e.Timestamp)
			suffix = ` <span class="kiln-msg-tool-elapsed">(` + render.Escape(formatElapsed(d)) + `)</span>`
		} else {
			// Live ticker, runtime rewrites text every 200ms relative
			// to the call timestamp so pending tools surface their age.
			suffix = fmt.Sprintf(` <span class="kiln-msg-tool-elapsed kiln-msg-tool-pending">(running… <span data-cui-tick-elapsed="%d">…</span>)</span>`,
				e.Timestamp.UnixMilli())
		}
		fmt.Fprintf(b, `<li class="kiln-msg kiln-msg-tool" data-call-id="%s" data-tool="%s" title="%s">%s %s %s%s</li>`,
			render.Escape(e.Call.CallID), render.Escape(e.Call.Name), render.Escape(formatRowTime(e.Timestamp)),
			render.Escape(toolIcon(e.Call.Name)), render.Escape(e.Call.Name),
			render.Escape(summarizeArgs(e.Call.Args)), suffix)
		return
	}
	if e.Result != nil {
		cls := "kiln-msg-tool"
		if !e.Result.OK {
			cls = "kiln-msg-tool-error"
		}
		// Echo the tool name on the result row so a long log is
		// readable without scrolling up to find the matching call.
		var name string
		if c, ok := callByID[e.Result.CallID]; ok && c.Call != nil {
			name = c.Call.Name
		}
		var txt string
		if e.Result.OK {
			if name != "" {
				txt = "← ok · " + name
			} else {
				txt = "← ok"
			}
		} else {
			// Errors: distinct ✗ prefix so a long log scans for failures
			// without reading every word; tool name + kind + message;
			// hint appended if the protocol surfaced one (e.g.
			// 'add a propose_plan first' for destructive ops).
			if name != "" {
				txt = "✗ " + name + " · " + e.Result.Kind + ": " + e.Result.Error
			} else {
				txt = "✗ " + e.Result.Kind + ": " + e.Result.Error
			}
			if e.Result.Hint != "" {
				txt += " — " + e.Result.Hint
			}
		}
		// On failure with a known matching call, append a small
		// retry shortcut that pre-fills the chat input with a
		// retry prompt referencing the original tool + args.
		var retryBtn string
		if !e.Result.OK {
			if c, ok := callByID[e.Result.CallID]; ok && c.Call != nil {
				prompt := "retry the failed " + c.Call.Name + " call (" + summarizeArgs(c.Call.Args) + "): "
				retryBtn = fmt.Sprintf(` <button type="button" class="kiln-msg-retry" data-cui-fill-input=".kiln-input" data-cui-fill-text="%s" title="Retry this tool with edits">↻ retry</button>`,
					render.Escape(prompt))
			}
		}
		fmt.Fprintf(b, `<li class="kiln-msg %s" data-call-id="%s" title="%s">%s%s</li>`,
			cls, render.Escape(e.Result.CallID), render.Escape(formatRowTime(e.Timestamp)), render.Escape(txt), retryBtn)
		return
	}
}

// formatRowTime renders a timestamp the way users want to read it
// when hovering: 'Mon 15:04:05.123' for recent rows, dropping the
// weekday once it's irrelevant. Local time so it matches the wall
// clock in the user's terminal.
func formatRowTime(t time.Time) string {
	return t.Local().Format("Mon 15:04:05.000")
}

// toolIcon returns a category-distinguishing prefix for a tool name
// so a long log scans by shape, not by reading every word. Mutating
// vs read vs plan vs meta show different glyphs; unknown tools fall
// back to the neutral "→".
func toolIcon(name string) string {
	switch name {
	case "add_entity", "update_entity", "delete_entity",
		"add_field", "delete_field":
		return "▢" // entity-shape
	case "add_page", "delete_page":
		return "◇" // page-shape
	case "add_hook", "delete_hook":
		return "⌖" // hook-shape
	case "add_route", "delete_route":
		return "⚙" // route-shape
	case "add_seed":
		return "✿" // seed-shape
	case "propose_plan", "approve_plan", "reject_plan":
		return "❘" // plan-shape
	case "world_get":
		return "◈" // read-only
	case "set_app_config", "set_scaffold", "set_theme":
		return "✦" // app-meta
	case "undo", "reset_session":
		return "↶" // history meta
	case "chat":
		return "💬"
	}
	return "→"
}

func formatElapsed(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < 10*time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// formatRelTime returns a brief relative-time string like '12s ago',
// '4m ago', '1h ago', enough context for plan cards / chat rows
// to convey freshness without taking too much space.
func formatRelTime(t time.Time) string {
	d := time.Since(t)
	if d < 0 {
		return "just now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func renderPlanCard(b *strings.Builder, p *journal.Plan, primary bool) {
	collapsed := p.Approved || p.Rejected
	cls := "kiln-msg kiln-msg-plan"
	if collapsed {
		cls += " kiln-msg-plan-collapsed"
	}
	b.WriteString(`<li class="` + cls + `" data-plan-id="` + render.Escape(p.PlanID) + `">`)
	fmt.Fprintf(b, `<div class="kiln-plan-head"><span class="kiln-plan-title">Plan: %s</span>`, render.Escape(p.PlanID))
	fmt.Fprintf(b, `<span class="kiln-plan-when" title="%s">proposed %s</span>`,
		render.Escape(formatRowTime(p.ProposedAt)), render.Escape(formatRelTime(p.ProposedAt)))
	if collapsed && len(p.Steps) > 0 {
		fmt.Fprintf(b, `<span class="kiln-plan-stepcount">(%s)</span>`, render.Escape(pluralize(len(p.Steps), "step", "steps")))
	}
	if p.Reason != "" {
		fmt.Fprintf(b, `<span class="kiln-plan-reason">%s</span>`, render.Escape(p.Reason))
	}
	b.WriteString(`</div>`)
	if !collapsed && len(p.Steps) > 0 {
		b.WriteString(`<ol class="kiln-plan-steps">`)
		for _, s := range p.Steps {
			fmt.Fprintf(b, `<li>%s</li>`, render.Escape(s))
		}
		b.WriteString(`</ol>`)
	}
	if !collapsed && len(p.Targets) > 0 {
		b.WriteString(`<div class="kiln-plan-targets"><span class="kiln-plan-targets-label">Will run: </span>`)
		for i, t := range p.Targets {
			if i > 0 {
				b.WriteString(`, `)
			}
			cls := "kiln-plan-target"
			if strings.HasPrefix(t.Op, "delete_") {
				cls += " kiln-plan-target-destructive"
			}
			fmt.Fprintf(b, `<span class="%s">%s %s</span>`, cls, render.Escape(t.Op), render.Escape(t.Name))
		}
		b.WriteString(`</div>`)
	}
	switch {
	case p.Approved:
		b.WriteString(`<div class="kiln-plan-status kiln-plan-status-approved">✓ Approved</div>`)
	case p.Rejected:
		b.WriteString(`<div class="kiln-plan-status kiln-plan-status-rejected">✕ Rejected`)
		if p.RejectReason != "" {
			b.WriteString(`: ` + render.Escape(p.RejectReason))
		}
		b.WriteString(`</div>`)
	default:
		// Approve / Reject / Modify. Modify pre-fills the input with
		// a refinement prompt so the user has a one-click path to
		// nudge the plan instead of binary accept/decline. The
		// most recent unresolved plan ('primary') gets Y/N keyboard
		// shortcuts on its Approve/Reject buttons + a kbd hint badge.
		approveExtra := ""
		rejectExtra := ""
		modifyExtra := ""
		approveLabel := "Approve"
		rejectLabel := "Reject"
		modifyLabel := "Modify…"
		if primary {
			approveExtra = ` data-hui-shortcut-click="y" aria-keyshortcuts="y"`
			rejectExtra = ` data-hui-shortcut-click="n" aria-keyshortcuts="n"`
			modifyExtra = ` data-hui-shortcut-click="m" aria-keyshortcuts="m"`
			approveLabel = `Approve <kbd class="kiln-kbd">Y</kbd>`
			rejectLabel = `Reject <kbd class="kiln-kbd">N</kbd>`
			modifyLabel = `Modify… <kbd class="kiln-kbd">M</kbd>`
		}
		fmt.Fprintf(b,
			`<div class="kiln-plan-actions">`+
				`<button type="button" class="kiln-plan-btn kiln-plan-btn-approve" `+
				`data-plan-action="approve" data-plan-id="%s" `+
				`data-cui-rpc="/kiln/panel/approve_plan"  `+
				`data-cui-rpc-body='%s'%s>%s</button>`+
				`<button type="button" class="kiln-plan-btn kiln-plan-btn-reject" `+
				`data-plan-action="reject" data-plan-id="%s" `+
				`data-cui-rpc="/kiln/panel/reject_plan"  `+
				`data-cui-rpc-body='%s'%s>%s</button>`+
				`<button type="button" class="kiln-plan-btn kiln-plan-btn-modify" `+
				`data-cui-fill-input=".kiln-input" `+
				`data-cui-fill-text="Refine plan %s: "%s>%s</button>`+
				`</div>`,
			render.Escape(p.PlanID), attrJSON(map[string]string{"plan_id": p.PlanID}), approveExtra, approveLabel,
			render.Escape(p.PlanID), attrJSON(map[string]string{"plan_id": p.PlanID}), rejectExtra, rejectLabel,
			render.Escape(p.PlanID), modifyExtra, modifyLabel)
	}
	b.WriteString(`</li>`)
}

// --- RPC handlers ----------------------------------------------------

// All RPC handlers return a small JSON ack. The actual log update flows
// to the panel via the /state poll (a successful RPC triggers an
// immediate re-fetch), that's the only path that should write to
// chat_html.

func (pe *panelEnv) serveSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPanelBody)
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		// Don't 4xx on empty, that would surface as an RPC failure
		// in the runtime. Silent ack: nothing to do, no journal write.
		ack(w)
		return
	}
	pe.tools.Chat(r.Context(), protocol.ChatArgs{Role: "user", Text: body.Text})
	ack(w)
}

func (pe *panelEnv) serveReset(w http.ResponseWriter, r *http.Request) {
	pe.tools.ResetSession(r.Context(), protocol.ResetSessionArgs{})
	ack(w)
}

func (pe *panelEnv) serveApprove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlanID string `json:"plan_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPanelBody)
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	pe.tools.ApprovePlan(r.Context(), protocol.ApprovePlanArgs{PlanID: body.PlanID})
	ack(w)
}

func (pe *panelEnv) serveReject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlanID string `json:"plan_id"`
		Reason string `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPanelBody)
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	pe.tools.RejectPlan(r.Context(), protocol.RejectPlanArgs{PlanID: body.PlanID, Reason: body.Reason})
	ack(w)
}

func (pe *panelEnv) serveUndo(w http.ResponseWriter, _ *http.Request) {
	pe.tools.Undo(context.Background(), protocol.UndoArgs{})
	ack(w)
}

func ack(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// --- helpers ---------------------------------------------------------

func summarizeArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	// The preview renders journaled envelopes AND journaled world-edit
	// payloads; both can carry credential-shaped values (set_app_config
	// with a db_url/jwt_secret). Mask before previewing: the row must
	// stay diagnosable (name, api_prefix visible) without quoting the
	// credential's first bytes.
	args = maskCredentialArgs(args)
	if ent, ok := args["entity"].(map[string]any); ok {
		name, _ := ent["name"].(string)
		fields, _ := ent["fields"].([]any)
		return "name=" + name + " fields=" + strconv.Itoa(len(fields))
	}
	if page, ok := args["page"].(map[string]any); ok {
		path, _ := page["path"].(string)
		return "path=" + path
	}
	if route, ok := args["route"].(map[string]any); ok {
		method, _ := route["method"].(string)
		path, _ := route["path"].(string)
		return method + " " + path
	}
	if hook, ok := args["hook"].(map[string]any); ok {
		id, _ := hook["id"].(string)
		entity, _ := hook["entity"].(string)
		when, _ := hook["when"].(string)
		return "id=" + id + " " + entity + "/" + when
	}
	if seed, ok := args["seed"].(map[string]any); ok {
		entity, _ := seed["entity"].(string)
		rows, _ := seed["rows"].([]any)
		return "entity=" + entity + " rows=" + strconv.Itoa(len(rows))
	}
	// fallback: short JSON
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return "args=?"
	}
	return textcut.Ellipsis(strings.TrimSpace(buf.String()), 80)
}

func summarizeWorldEdit(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	// jsonexact: the fallback preview re-encodes the payload, and a plain
	// decode printed 9007199254740993 as 9007199254740992.
	var args map[string]any
	if err := jsonexact.Unmarshal(payload, &args); err != nil {
		return ""
	}
	return summarizeArgs(args)
}

func stripPagePrefix(s string) string {
	page, rest := splitPagePrefix(s)
	if page == "" {
		return s
	}
	return rest
}

// splitPagePrefix peels the "[page=/foo] " context header that the
// widget prepends so the panel can render the page as a chip alongside
// the message text. Returns ("", s) when no prefix is present.
func splitPagePrefix(s string) (page, rest string) {
	if !strings.HasPrefix(s, "[page=") {
		return "", s
	}
	end := strings.Index(s, "] ")
	if end <= 0 {
		return "", s
	}
	body := s[len("[page="):end]
	if i := strings.Index(body, " "); i >= 0 {
		// "[page=/x ?q=1]". Drop the query suffix from the chip text.
		body = body[:i]
	}
	return body, s[end+2:]
}

// attrJSON renders v as JSON for embedding in an HTML attribute.
//
// Hand-building the JSON and escaping the pieces cannot work: render.Escape
// turns a `"` inside a value into &quot;, which the browser decodes
// back to a bare quote INSIDE the JSON string, corrupting the document
// the runtime then parses. Encoding first and escaping the whole
// result round-trips exactly.
func attrJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return render.Escape(string(b))
}
