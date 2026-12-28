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
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

const maxPanelBody = 1 << 20

// AgentStateFn returns the JSON-shaped agent registry snapshot for the panel settings modal.
type AgentStateFn func() any

// MountPanel registers Kiln's floating chat panel and companion modals on r.
func MountPanel(r *router.Router, l *live.Live, tools *protocol.Tools, agentState AgentStateFn) {
	pe := &panelEnv{live: l, tools: tools, agentState: agentState}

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
		Poll(2*time.Second).
		RPC("POST", "/kiln/panel/send", sameOriginOnly(http.HandlerFunc(pe.serveSend))).
		RPC("POST", "/kiln/panel/reset", sameOriginOnly(http.HandlerFunc(pe.serveReset))).
		RPC("POST", "/kiln/panel/approve_plan", sameOriginOnly(http.HandlerFunc(pe.serveApprove))).
		RPC("POST", "/kiln/panel/reject_plan", sameOriginOnly(http.HandlerFunc(pe.serveReject))).
		RPC("POST", "/kiln/panel/undo", sameOriginOnly(http.HandlerFunc(pe.serveUndo))).
		Build()

	def.ExtraCSS = widgetCSS
	widget.Mount(r, &def)

	settings := preset.Modal("kiln-agent-settings").
		Hidden().
		DeepLink("modal", "agent-settings").
		Slot("body", htmlComp{html: pe.agentSettingsHTML()}).
		Signal("agent_list_html", widget.SignalFunc(func() (any, error) {
			return pe.agentListHTML(), nil
		})).
		Build()
	settings.ExtraCSS = widgetCSS
	widget.Mount(r, &settings)

	help := preset.Modal("kiln-help").
		Hidden().
		DeepLink("modal", "help").
		Slot("body", htmlComp{html: pe.helpHTML()}).
		Build()
	help.ExtraCSS = widgetCSS
	widget.Mount(r, &help)

	resetConfirm := preset.Modal("kiln-reset-confirm").
		Hidden().
		DeepLink("modal", "reset-confirm").
		Slot("body", htmlComp{html: pe.resetConfirmHTML()}).
		Build()
	resetConfirm.ExtraCSS = widgetCSS
	widget.Mount(r, &resetConfirm)

	widget.MountRuntime(r)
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
		`<p class="kiln-modal-sub">Currently live: <strong data-cui-signal="world_snapshot">` + render.Escape(pe.worldSnapshotText()) + `</strong>. Reset wipes the journal, drops the live DB schema, and clears the chat. Anything not frozen is gone.</p>` +
		`<p class="kiln-modal-tip">Snapshot first with <code>kiln freeze --diff</code> in your terminal: emits a review summary you can paste into a commit message before resetting.</p>` +
		`<div class="kiln-modal-actions">` +
		`<button type="button" class="kiln-modal-cancel" data-cui-action="close">Cancel <kbd class="kiln-kbd">Esc</kbd></button>` +
		`<button type="button" class="kiln-modal-apply kiln-modal-danger" data-cui-rpc="/kiln/panel/reset" data-cui-rpc-refresh="kiln-panel" data-cui-rpc-close>Reset</button>` +
		`</div>` +
		`</div>`
}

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

	b.WriteString(`<form class="kiln-adapter-list" data-cui-rpc="/kiln/agent" data-cui-rpc-close>`)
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

type panelEnv struct {
	live       *live.Live
	tools      *protocol.Tools
	agentState AgentStateFn
}

type htmlComp struct{ html string }

func (h htmlComp) Render() render.HTML { return render.HTML(h.html) }

func (pe *panelEnv) headerHTML() string {
	return `<div class="kiln-panel-head">` +
		`<span class="kiln-panel-conn" title="Live connection status" aria-label="Live connection status"></span>` +
		`<span class="kiln-panel-title">Kiln</span>` +
		`<span class="kiln-panel-page">/</span>` +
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

func (pe *panelEnv) worldSnapshotText() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = worldSnapshotTextLocked(sess.World) })
	return out
}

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

func (pe *panelEnv) worldSnapshotTooltip() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = worldSnapshotTooltipLocked(sess.World) })
	return out
}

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

func lastUserMessageMillisLocked(chat []journal.ChatEvent) int64 {
	for _, c := range slices.Backward(chat) {
		if c.Kind == journal.KindChatUser {
			return c.Timestamp.UnixMilli()
		}
	}
	return 0
}

func quickstartExamplesLocked(w *world.World) []string {
	if w == nil || len(w.Entities) == 0 {
		return []string{
			"add an entity called notes with title (string) and body (text)",
			"build me a small blog: posts and authors with a one-to-many relation",
			"add a page at /dashboard listing all entities with row counts",
		}
	}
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

func (pe *panelEnv) logHTMLForCurrent() string {
	var out string
	pe.live.ReadSession(func(sess *journal.Session) { out = pe.logHTMLForCurrentLocked(sess) })
	return out
}

type timelineItem struct {
	ts      time.Time
	kind    string
	chat    *journal.ChatEvent
	plan    *journal.Plan
	op      journal.Op
	payload json.RawMessage
}

func (pe *panelEnv) logHTMLForCurrentLocked(sess *journal.Session) string {
	var b strings.Builder
	writeQuickstartTray(&b, sess)
	b.WriteString(`<ol class="kiln-log" id="kiln-log">`)

	items, resultByCall, callByID := pe.collectTimelineItemsLocked(sess)
	latestUnresolvedID := latestUnresolvedPlanID(items)
	writeTimelineItems(&b, items, latestUnresolvedID, resultByCall, callByID)
	if pe.isInFlight() {
		calls, pending := toolCountsLocked(sess.Chat)
		b.WriteString(thinkingRowHTMLLocked(calls, pending, lastUserMessageMillisLocked(sess.Chat)))
	}
	b.WriteString(`</ol>`)
	return b.String()
}

func writeQuickstartTray(b *strings.Builder, sess *journal.Session) {
	if len(sess.Chat) != 0 || len(sess.Plans) != 0 {
		return
	}
	examples := quickstartExamplesLocked(sess.World)
	if len(examples) == 0 {
		return
	}
	b.WriteString(`<div class="kiln-quickstart">`)
	b.WriteString(`<div class="kiln-quickstart-label">try one of these:</div>`)
	for _, ex := range examples {
		fmt.Fprintf(b, `<button type="button" class="kiln-quickstart-btn" data-cui-fill-input=".kiln-input">%s</button>`, render.Escape(ex))
	}
	b.WriteString(`</div>`)
}

func (pe *panelEnv) collectTimelineItemsLocked(sess *journal.Session) ([]timelineItem, map[string]*journal.ChatEvent, map[string]*journal.ChatEvent) {
	items := make([]timelineItem, 0, len(sess.Chat)+len(sess.Plans))
	resultByCall := map[string]*journal.ChatEvent{}
	callByID := map[string]*journal.ChatEvent{}
	for i := range sess.Chat {
		e := sess.Chat[i]
		items = append(items, timelineItem{ts: e.Timestamp, kind: "chat", chat: &e})
		if e.Call != nil {
			callByID[e.Call.CallID] = &e
		}
		if e.Result != nil {
			resultByCall[e.Result.CallID] = &e
		}
	}
	for _, p := range sess.Plans {
		//gofastr:allow(mapwriter) items is sorted by timestamp right below with an insertion sort
		items = append(items, timelineItem{ts: p.ProposedAt, kind: "plan", plan: p})
	}
	items = appendWorldEditItems(items, pe.live.Journal())
	sortTimelineItems(items)
	return items, resultByCall, callByID
}

func appendWorldEditItems(items []timelineItem, j journal.Journal) []timelineItem {
	entries, err := j.Read()
	if err != nil {
		return items
	}
	for _, e := range entries {
		if e.Kind == journal.KindWorldEdit {
			items = append(items, timelineItem{ts: e.Timestamp, kind: "world_edit", op: e.Op, payload: e.Payload})
		}
	}
	return items
}

func sortTimelineItems(items []timelineItem) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].ts.Before(items[j-1].ts); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func latestUnresolvedPlanID(items []timelineItem) string {
	var latestID string
	var latestAt time.Time
	for _, it := range items {
		if it.kind != "plan" || it.plan == nil || it.plan.Approved || it.plan.Rejected {
			continue
		}
		if it.plan.ProposedAt.After(latestAt) {
			latestAt = it.plan.ProposedAt
			latestID = it.plan.PlanID
		}
	}
	return latestID
}

func writeTimelineItems(b *strings.Builder, items []timelineItem, latestUnresolvedID string, resultByCall, callByID map[string]*journal.ChatEvent) {
	prevWasUser := false
	for i, it := range items {
		isUser := it.kind == "chat" && it.chat != nil && it.chat.Kind == journal.KindChatUser
		if i > 0 && isUser && !prevWasUser {
			b.WriteString(`<li class="kiln-turn-divider" aria-hidden="true"></li>`)
		}
		switch it.kind {
		case "chat":
			renderChatEvent(b, it.chat, resultByCall, callByID)
		case "plan":
			renderPlanCard(b, it.plan, it.plan.PlanID == latestUnresolvedID)
		case "world_edit":
			fmt.Fprintf(b, `<li class="kiln-msg kiln-msg-tool" data-tool="%s">✦ %s %s</li>`,
				render.Escape(string(it.op)), render.Escape(string(it.op)), render.Escape(summarizeWorldEdit(it.payload)))
		}
		prevWasUser = isUser
	}
}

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
	switch {
	case e.Message != nil:
		renderChatMessageRow(b, e)
	case e.Call != nil:
		renderToolCallRow(b, e, resultByCall)
	case e.Result != nil:
		renderToolResultRow(b, e, callByID)
	}
}

func renderChatMessageRow(b *strings.Builder, e *journal.ChatEvent) {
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
}

func renderToolCallRow(b *strings.Builder, e *journal.ChatEvent, resultByCall map[string]*journal.ChatEvent) {
	var suffix string
	if r, ok := resultByCall[e.Call.CallID]; ok {
		d := r.Timestamp.Sub(e.Timestamp)
		suffix = ` <span class="kiln-msg-tool-elapsed">(` + render.Escape(formatElapsed(d)) + `)</span>`
	} else {
		suffix = fmt.Sprintf(` <span class="kiln-msg-tool-elapsed kiln-msg-tool-pending">(running… <span data-cui-tick-elapsed="%d">…</span>)</span>`,
			e.Timestamp.UnixMilli())
	}
	fmt.Fprintf(b, `<li class="kiln-msg kiln-msg-tool" data-call-id="%s" data-tool="%s" title="%s">%s %s %s%s</li>`,
		render.Escape(e.Call.CallID), render.Escape(e.Call.Name), render.Escape(formatRowTime(e.Timestamp)),
		render.Escape(toolIcon(e.Call.Name)), render.Escape(e.Call.Name),
		render.Escape(summarizeArgs(e.Call.Args)), suffix)
}

func renderToolResultRow(b *strings.Builder, e *journal.ChatEvent, callByID map[string]*journal.ChatEvent) {
	cls := "kiln-msg-tool"
	if !e.Result.OK {
		cls = "kiln-msg-tool-error"
	}
	var matchedCall *journal.ToolCallPayload
	if c, ok := callByID[e.Result.CallID]; ok && c.Call != nil {
		matchedCall = c.Call
	}
	txt := formatToolResultText(e.Result, matchedCall)
	retryBtn := formatToolRetryButton(e.Result, matchedCall)
	fmt.Fprintf(b, `<li class="kiln-msg %s" data-call-id="%s" title="%s">%s%s</li>`,
		cls, render.Escape(e.Result.CallID), render.Escape(formatRowTime(e.Timestamp)), render.Escape(txt), retryBtn)
}

func formatToolResultText(res *journal.ToolResultPayload, call *journal.ToolCallPayload) string {
	name := ""
	if call != nil {
		name = call.Name
	}
	if res.OK {
		if name != "" {
			return "← ok · " + name
		}
		return "← ok"
	}
	txt := "✗ " + res.Kind + ": " + res.Error
	if name != "" {
		txt = "✗ " + name + " · " + res.Kind + ": " + res.Error
	}
	if res.Hint != "" {
		txt += " — " + res.Hint
	}
	return txt
}

func formatToolRetryButton(res *journal.ToolResultPayload, call *journal.ToolCallPayload) string {
	if res.OK || call == nil {
		return ""
	}
	prompt := "retry the failed " + call.Name + " call (" + summarizeArgs(call.Args) + "): "
	return fmt.Sprintf(` <button type="button" class="kiln-msg-retry" data-cui-fill-input=".kiln-input" data-cui-fill-text="%s" title="Retry this tool with edits">↻ retry</button>`,
		render.Escape(prompt))
}

func formatRowTime(t time.Time) string {
	return t.Local().Format("Mon 15:04:05.000")
}

func toolIcon(name string) string {
	switch name {
	case "add_entity", "update_entity", "delete_entity",
		"add_field", "delete_field":
		return "▢"
	case "add_page", "delete_page":
		return "◇"
	case "add_hook", "delete_hook":
		return "⌖"
	case "add_route", "delete_route":
		return "⚙"
	case "add_seed":
		return "✿"
	case "propose_plan", "approve_plan", "reject_plan":
		return "❘"
	case "world_get":
		return "◈"
	case "set_app_config", "set_scaffold", "set_theme":
		return "✦"
	case "undo", "reset_session":
		return "↶"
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
	writePlanHead(b, p, collapsed)
	if !collapsed {
		writePlanSteps(b, p.Steps)
		writePlanTargets(b, p.Targets)
	}
	writePlanFooter(b, p, primary)
	b.WriteString(`</li>`)
}

func writePlanHead(b *strings.Builder, p *journal.Plan, collapsed bool) {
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
}

func writePlanSteps(b *strings.Builder, steps []string) {
	if len(steps) == 0 {
		return
	}
	b.WriteString(`<ol class="kiln-plan-steps">`)
	for _, s := range steps {
		fmt.Fprintf(b, `<li>%s</li>`, render.Escape(s))
	}
	b.WriteString(`</ol>`)
}

func writePlanTargets(b *strings.Builder, targets []journal.PlanTarget) {
	if len(targets) == 0 {
		return
	}
	b.WriteString(`<div class="kiln-plan-targets"><span class="kiln-plan-targets-label">Will run: </span>`)
	for i, t := range targets {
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

func writePlanFooter(b *strings.Builder, p *journal.Plan, primary bool) {
	if p.Approved {
		b.WriteString(`<div class="kiln-plan-status kiln-plan-status-approved">✓ Approved</div>`)
		return
	}
	if p.Rejected {
		b.WriteString(`<div class="kiln-plan-status kiln-plan-status-rejected">✕ Rejected`)
		if p.RejectReason != "" {
			b.WriteString(`: ` + render.Escape(p.RejectReason))
		}
		b.WriteString(`</div>`)
		return
	}
	writePlanActions(b, p.PlanID, primary)
}

func writePlanActions(b *strings.Builder, planID string, primary bool) {
	approveExtra, rejectExtra, modifyExtra := "", "", ""
	approveLabel, rejectLabel, modifyLabel := "Approve", "Reject", "Modify…"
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
		render.Escape(planID), attrJSON(map[string]string{"plan_id": planID}), approveExtra, approveLabel,
		render.Escape(planID), attrJSON(map[string]string{"plan_id": planID}), rejectExtra, rejectLabel,
		render.Escape(planID), modifyExtra, modifyLabel)
}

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

func summarizeArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return "args=?"
	}
	return textsafe.Truncate(strings.TrimSpace(buf.String()), 96)
}

func summarizeWorldEdit(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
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
		body = body[:i]
	}
	return body, s[end+2:]
}

func attrJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return render.Escape(string(b))
}
