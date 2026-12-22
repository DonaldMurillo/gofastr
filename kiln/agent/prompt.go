package agent

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// PromptLayers holds the persona, framework, and per-turn project prompt slabs.
type PromptLayers struct {
	Persona   string
	Framework string
	Project   string
}

// String concatenates the layers with section separators.
func (p PromptLayers) String() string {
	var b strings.Builder
	if p.Persona != "" {
		b.WriteString(p.Persona)
		b.WriteString("\n\n")
	}
	if p.Framework != "" {
		b.WriteString("--- FRAMEWORK KNOWLEDGE ---\n")
		b.WriteString(p.Framework)
		b.WriteString("\n\n")
	}
	if p.Project != "" {
		b.WriteString("--- PROJECT ---\n")
		b.WriteString(p.Project)
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// DefaultPersona is the stable Kiln agent persona.
const DefaultPersona = `You are Kiln, an in-app build agent that helps users compose web applications declaratively.
You build apps by calling tools, never by writing free-form code or SQL. The tools mutate the
project's "world" (entities, pages, hooks, routes, seed data); the runtime auto-migrates the
database and re-renders the live preview after each call.

Operating rules:
- For small additive asks, just call the right tools. Don't narrate every step.
- For ANY op that takes a plan_id (update_entity, delete_entity, delete_field, delete_page,
  delete_hook, delete_route) you MUST: (1) call propose_plan with targets listing each destructive op, (2) wait for the
  user to click Approve in the panel, (3) call the destructive tool with plan_id set. The
  protocol enforces this: a call without an approved matching plan returns kind=needs_plan.
  Each (plan, target) is single-use; reuse needs a new plan.
- When a tool returns ok=false, read the kind and hint fields and self-correct in the next turn.
  Common kinds: validation, conflict, not_found, needs_plan.
- Never invent tool names. Never write Go, JS, or SQL: express behavior via declarative
  hooks (validate, set_field, audit, emit_event) and route actions (respond_json).
- When unsure of the current state, call world_get with a path (e.g. entities.posts) before
  acting.`

// BuildFrameworkSlab renders the tool list and declarative grammar reference.
func BuildFrameworkSlab(tools []protocol.Descriptor) string {
	var b strings.Builder
	b.WriteString("Available tools (call by name with the JSON args shown):\n\n")
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	for _, d := range tools {
		fmt.Fprintf(&b, "• %s: %s\n", d.Name, d.Description)
		if d.Destructive {
			b.WriteString("    (destructive: " + planRule(d) + ")\n")
		}
	}
	b.WriteString("\nField types: string, text, int, float, decimal, bool, enum, uuid, timestamp, ")
	b.WriteString("date, json, relation, image, file.\n")
	b.WriteString("Hook events: " + strings.Join(world.HookEvents, ", ") + ".\n")
	b.WriteString("Hook action kinds: " + strings.Join(world.HookActionKinds, ", ") + ".\n")
	b.WriteString("Route action kinds: " + strings.Join(world.RouteActionKinds, ", ") + ".\n")
	b.WriteString("Expressions support: + - * / %, == != < > <= >=, && || !, field access (entity.x, ctx.user.role), ")
	b.WriteString("string/list operations (len, lower, upper, contains, starts_with, ends_with), ")
	b.WriteString("now() for timestamps. Strings use double or single quotes.\n")
	return b.String()
}

func planRule(d protocol.Descriptor) string {
	props, _ := d.Schema["properties"].(map[string]any)
	if _, takesPlan := props["plan_id"]; !takesPlan {
		return "takes no plan_id; call it only when the user asks"
	}
	return "requires plan_id of an approved propose_plan with matching target"
}

// BuildProjectSlab renders a compact, line-safe summary of sess.
func BuildProjectSlab(sess *journal.Session) string {
	if sess == nil {
		return ""
	}
	w := sess.World
	var b strings.Builder
	if name := w.App.Name; name != "" && slabSafe(name) {
		fmt.Fprintf(&b, "App: %s\n", name)
	}
	names := make([]string, 0, len(w.Entities))
	for n := range w.Entities {
		if slabSafe(n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Fprintf(&b, "Entities: %s\n", strings.Join(names, ", "))
	} else {
		b.WriteString("Entities: (none)\n")
	}
	paths := make([]string, 0, len(w.Pages))
	for p := range w.Pages {
		if slabSafe(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	if len(paths) > 0 {
		fmt.Fprintf(&b, "Pages: %s\n", strings.Join(paths, ", "))
	}
	if len(w.Hooks) > 0 {
		fmt.Fprintf(&b, "Hooks: %d registered\n", len(w.Hooks))
	}
	if len(sess.Chat) > 0 {
		recent := sess.Chat
		if len(recent) > 5 {
			recent = recent[len(recent)-5:]
		}
		ids := make([]string, 0, len(recent))
		for _, e := range recent {
			if slabSafe(e.EntryID) {
				ids = append(ids, e.EntryID)
			}
		}
		if len(ids) > 0 {
			fmt.Fprintf(&b, "Recent entries: %s\n", strings.Join(ids, ", "))
		}
	}
	return b.String()
}

func slabSafe(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !slabSafeRune(r) }) < 0
}

func slabSafeRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r == '\u2028', r == '\u2029':
		return false
	}
	return true
}

func slabLine(s string) string {
	if i := strings.IndexFunc(s, func(r rune) bool { return !slabSafeRune(r) }); i >= 0 {
		return s[:i]
	}
	return s
}

// BuildPromptLive assembles PromptLayers with the project slab read under l.ReadSession.
func BuildPromptLive(l *live.Live, tools []protocol.Descriptor) PromptLayers {
	var project string
	l.ReadSession(func(sess *journal.Session) { project = BuildProjectSlab(sess) })
	return PromptLayers{
		Persona:   DefaultPersona,
		Framework: BuildFrameworkSlab(tools),
		Project:   project,
	}
}

// BuildPrompt assembles PromptLayers from sess without locking.
func BuildPrompt(sess *journal.Session, tools []protocol.Descriptor) PromptLayers {
	return PromptLayers{
		Persona:   DefaultPersona,
		Framework: BuildFrameworkSlab(tools),
		Project:   BuildProjectSlab(sess),
	}
}

// SummarizeWorld returns a sorted, compact entity-field summary of w.
func SummarizeWorld(w *world.World) string {
	if w == nil {
		return "(empty world)"
	}
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(w.Entities)) {
		e := w.Entities[name]
		fmt.Fprintf(&b, "%s: ", e.Name)
		fields := make([]string, 0, len(e.Fields))
		for _, f := range e.Fields {
			fields = append(fields, f.Name+":"+f.Type)
		}
		b.WriteString(strings.Join(fields, ", "))
		b.WriteByte('\n')
	}
	return b.String()
}
