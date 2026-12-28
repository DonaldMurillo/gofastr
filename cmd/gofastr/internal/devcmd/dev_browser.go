package devcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/devbrowser"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/samepath"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

const (
	browserMaxSteps = 30
	browserMinSide  = 200
	browserMaxSide  = 4000
)

var browserSteps = []string{"click", "fill", "press", "select", "hover", "scroll_to", "wait_text", "back", "reload"}

const targetHelp = "A reference from the outline such as e12, text=Save for the element that shows those words, or a CSS selector."

func object(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func field(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

// browserTools drive a headless browser that belongs to the bridge, so a page stays open across the app's restarts.
func (b *devBridge) browserTools() []bridgeTool {
	return []bridgeTool{
		{
			name: "browser_open",
			description: "Open a page of the app in a real headless browser and return its status, title, console output, failed requests, " +
				"whether it overflows sideways, and an outline of what is on it, with a reference such as [e12] on every element. " +
				"Use it to check a page after an edit. Works signed in as a user, on a phone-sized window, and in dark mode.",
			schema: object([]string{"path"}, map[string]any{
				"path":       field("string", "Path and query in the app, starting with /."),
				"as":         field("string", "Sign in as this user first (email or id, see dev_users). Omit to keep the session the browser has."),
				"signed_out": field("boolean", "Drop the browser's cookies first."),
				"phone":      field("boolean", "Use a 390x844 touch window. Default 1280x800."),
				"width":      map[string]any{"type": "integer", "minimum": browserMinSide, "maximum": browserMaxSide, "description": "Window width."},
				"height":     map[string]any{"type": "integer", "minimum": browserMinSide, "maximum": browserMaxSide, "description": "Window height."},
				"scheme":     map[string]any{"type": "string", "enum": []any{"light", "dark"}, "description": "Colour scheme to ask the page for."},
			}),
			handler: b.browserOpen,
			effect:  movesBrowser,
		},
		{
			name: "browser_act",
			description: "Use the open page as a person would: click, fill, press keys, select, hover, scroll. Runs the steps in order, waits for the page to settle, " +
				"and returns the page as browser_open does. Dialogs are accepted.",
			schema: object([]string{"steps"}, map[string]any{
				"steps": map[string]any{"type": "array", "minItems": 1, "maxItems": browserMaxSteps, "items": object([]string{"do"}, map[string]any{
					"do":     map[string]any{"type": "string", "enum": anys(browserSteps)},
					"target": field("string", targetHelp),
					"value":  field("string", "What to fill, the option to select, the text to wait for, or the key to press: Enter, Tab, Escape, ArrowDown, …"),
				})},
			}),
			handler: b.onPage("browser_act", b.browserAct),
			effect:  acts,
		},
		{
			name:        "browser_page",
			description: "Read the open page again without touching it: `outline` (default), the `html` of the page or of one target, every line of its `console`, or every request in `network`.",
			schema: object(nil, map[string]any{
				"what":   map[string]any{"type": "string", "enum": []any{"outline", "html", "console", "network"}},
				"target": field("string", "For html. "+targetHelp),
			}),
			handler: b.onPage("browser_page", b.browserPage),
		},
		{
			name:        "browser_screenshot",
			description: "Look at the open page: a PNG of the window, of one element, or of the full page. Judge layout and styling by this, not by the markup.",
			schema: object(nil, map[string]any{
				"target":    field("string", "Capture only this element. "+targetHelp),
				"full_page": field("boolean", "Capture the whole page, down to 6000 pixels."),
			}),
			handler: b.onPage("browser_screenshot", b.browserScreenshot),
		},
		{
			name:        "browser_eval",
			description: "Run JavaScript in the open page and return its value; a promise is waited for. Use it for what the other tools do not show, such as a computed style.",
			schema:      object([]string{"js"}, map[string]any{"js": field("string", "An expression, or statements whose last one is the value.")}),
			handler:     b.onPage("browser_eval", b.browserEval),
			effect:      acts,
		},
		{
			name:        "browser_audit",
			description: "Check the open page for accessibility problems with axe, in light and in dark mode, and return each one with the elements it is on. The page reloads afterwards.",
			schema:      object(nil, map[string]any{}),
			handler:     b.onPage("browser_audit", b.browserAudit),
			effect:      movesBrowser,
		},
		{
			name:        "browser_taste_profile",
			description: "Read the project's active Taste Profile (density, preferred UI recipes, patterns to avoid, and target aesthetic metric bands) BEFORE writing UI code so generated screens match the team's craft standard.",
			schema: object(nil, map[string]any{
				"profile": field("string", "Optional preset name (default-product, swiss-editorial, dense-terminal, warm-tactile, brutal) or YAML file path to inspect instead of the project default."),
			}),
			handler: b.browserTasteProfile,
		},
		{
			name:        "browser_audit_ui",
			description: "Run GoFastr's 3-tier UI/UX layout and advisory taste auditor (horizontal overflow, layout shift on feedback, sidebar scroll-out, visual hierarchy, orphan wraps, Tier 0.5/1a taste scoring, local S1) on one page or every discovered app page.",
			schema: object(nil, map[string]any{
				"path":          field("string", "Optional single route starting with /. Omit to audit all pages discovered via app_pages."),
				"as":            field("string", "Optional dev user email or id to sign in as via dev_session before auditing."),
				"a11y":          field("boolean", "Also include axe-core accessibility violations."),
				"taste_profile": field("string", "Optional Taste Profile preset or YAML path overriding the project default."),
			}),
			handler: b.browserAuditUI,
			effect:  movesBrowser,
		},
	}
}

func anys(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func (b *devBridge) browserOpen(ctx context.Context, params map[string]any) (any, error) {
	var path, as string
	var view devbrowser.View
	var width, height float64
	if err := errors.Join(
		devstate.Arg(params, "path", &path), devstate.Arg(params, "as", &as), devstate.Arg(params, "signed_out", &view.SignOut),
		devstate.Arg(params, "phone", &view.Phone), windowSide(params, "width", &width), windowSide(params, "height", &height),
		devstate.Arg(params, "scheme", &view.Scheme),
	); err != nil {
		return nil, err
	}
	if !samepath.SameOrigin(path) {
		return nil, errors.New("path must start with a single / and hold no backslash: the browser opens only this app")
	}
	if as != "" && view.SignOut {
		return nil, errors.New("give either as or signed_out")
	}
	s, _, ok := b.settled(ctx, 0)
	if !ok {
		return b.appDown("browser_open")
	}
	if err := reachable(s.Addr); err != nil {
		return nil, err
	}
	view.URL, view.Width, view.Height = devstate.URL(s.Addr)+path, int(width), int(height)
	if as != "" {
		cookie, err := b.signIn(ctx, s, as)
		if err != nil {
			return nil, err
		}
		view.Cookie = cookie
	}
	return pageAnswer(b.browser.Open(ctx, view))
}

func (b *devBridge) onPage(name string, use mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, params map[string]any) (any, error) {
		if s, known, _ := b.settled(ctx, 0); known && moving(s) {
			return b.appDown(name)
		}
		return use(ctx, params)
	}
}

func windowSide(params map[string]any, name string, side *float64) error {
	if err := devstate.Arg(params, name, side); err != nil {
		return err
	}
	if _, given := params[name]; given && (*side < browserMinSide || *side > browserMaxSide) {
		return fmt.Errorf("%s must be from %d to %d", name, browserMinSide, browserMaxSide)
	}
	return nil
}

func pageAnswer(r devbrowser.Report, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return devstate.Answer(r, devstate.Section{Title: "outline", Text: r.Outline})
}

// signIn asks the app for a session as who, for the browser alone: the agent is never shown the cookie.
func (b *devBridge) signIn(ctx context.Context, app devstate.State, who string) (*devbrowser.Cookie, error) {
	var result appToolResult
	err := b.ask(ctx, app, "tools/call", map[string]any{"name": devstate.SessionTool, "arguments": map[string]any{"as": who}}, &result)
	if err != nil {
		return nil, fmt.Errorf("sign in as %s: %w (it needs battery/auth in the app)", who, err)
	}
	if len(result.Content) == 0 {
		return nil, errors.New("the app answered no session")
	}
	text := result.Content[0].Text
	if result.IsError {
		return nil, errors.New(text)
	}
	var session devstate.Session
	if err := json.Unmarshal([]byte(text), &session); err != nil || session.Name == "" {
		return nil, errors.New("the app answered no session")
	}
	return &devbrowser.Cookie{Name: session.Name, Value: session.Value, Secure: session.Secure}, nil
}

func (b *devBridge) browserAct(ctx context.Context, params map[string]any) (any, error) {
	var list []any
	if err := devstate.Arg(params, "steps", &list); err != nil {
		return nil, err
	}
	if len(list) == 0 || len(list) > browserMaxSteps {
		return nil, fmt.Errorf("give 1 to %d steps, not %d", browserMaxSteps, len(list))
	}
	steps := make([]devbrowser.Step, 0, len(list))
	for i, v := range list {
		step, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("step %d is not an object", i+1)
		}
		var s devbrowser.Step
		if err := errors.Join(devstate.Arg(step, "do", &s.Do), devstate.Arg(step, "target", &s.Target), devstate.Arg(step, "value", &s.Value)); err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		if !slices.Contains(browserSteps, s.Do) {
			return nil, fmt.Errorf("step %d: unknown step %q; there are %s", i+1, s.Do, strings.Join(browserSteps, ", "))
		}
		steps = append(steps, s)
	}
	return pageAnswer(b.browser.Act(ctx, steps))
}

func (b *devBridge) browserPage(ctx context.Context, params map[string]any) (any, error) {
	what, target := "outline", ""
	if err := errors.Join(devstate.Arg(params, "what", &what), devstate.Arg(params, "target", &target)); err != nil {
		return nil, err
	}
	switch what {
	case "html":
		html, cut, err := b.browser.HTML(ctx, target)
		if err != nil {
			return nil, err
		}
		return devstate.Answer(map[string]any{"truncated": cut}, devstate.Section{Title: "html", Text: html})
	case "console", "network":
		console, requests, err := b.browser.Traffic(ctx)
		if err != nil {
			return nil, err
		}
		if what == "console" {
			return map[string]any{"console": console}, nil
		}
		return map[string]any{"requests": requests}, nil
	}
	return pageAnswer(b.browser.Read(ctx))
}

func (b *devBridge) browserScreenshot(ctx context.Context, params map[string]any) (any, error) {
	var target string
	var full bool
	if err := errors.Join(devstate.Arg(params, "target", &target), devstate.Arg(params, "full_page", &full)); err != nil {
		return nil, err
	}
	png, err := b.browser.Screenshot(ctx, target, full)
	if err != nil {
		return nil, err
	}
	return mcp.ToolResult{Content: []mcp.Content{mcp.ImageContent(png, "image/png")}}, nil
}

func (b *devBridge) browserEval(ctx context.Context, params map[string]any) (any, error) {
	var js string
	if err := devstate.Arg(params, "js", &js); err != nil {
		return nil, err
	}
	value, err := b.browser.Eval(ctx, js)
	if err != nil {
		return nil, err
	}
	return map[string]any{"value": value}, nil
}

func (b *devBridge) browserAudit(ctx context.Context, _ map[string]any) (any, error) {
	found, err := b.browser.Audit(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"violations": found, "count": len(found)}, nil
}

func (b *devBridge) browserTasteProfile(_ context.Context, params map[string]any) (any, error) {
	var spec string
	if err := devstate.Arg(params, "profile", &spec); err != nil {
		return nil, err
	}
	root := b.projectRoot()
	rs, _, err := uiaudit.LoadRuleSetFromProject(root)
	if err != nil {
		return nil, err
	}
	profile, source, err := uiaudit.ResolveTasteProfile(spec, root, rs)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"source":          source,
		"profile":         profile,
		"builtin_presets": uiaudit.BuiltinTasteProfileNames(),
	}, nil
}

func (b *devBridge) browserAuditUI(ctx context.Context, params map[string]any) (any, error) {
	var path, as, tasteProfile string
	var includeA11y bool
	if err := errors.Join(
		devstate.Arg(params, "path", &path),
		devstate.Arg(params, "as", &as),
		devstate.Arg(params, "a11y", &includeA11y),
		devstate.Arg(params, "taste_profile", &tasteProfile),
	); err != nil {
		return nil, err
	}
	if path != "" && !samepath.SameOrigin(path) {
		return nil, errors.New("path must start with a single / and hold no backslash: the browser opens only this app")
	}
	s, _, ok := b.settled(ctx, 0)
	if !ok {
		return b.appDown("browser_audit_ui")
	}
	if err := reachable(s.Addr); err != nil {
		return nil, err
	}
	var pages []string
	if path != "" {
		pages = []string{path}
	}
	var localNeural uiaudit.NeuralAuditor
	if mp := auditgguf.ResolveModelPath("auto"); mp != "" {
		localNeural = auditgguf.NewLazyAuditor(mp)
	}
	root := b.projectRoot()
	ruleSet, _, err := uiaudit.LoadRuleSetFromProject(root)
	if err != nil {
		return nil, err
	}
	// The tool takes no LLM arguments, so a prompt rule runs on the one the
	// environment names, as gofastr audit ui does without its flags.
	var byoLLM uiaudit.NeuralAuditor
	llm := uiaudit.ResolveLLMConfig("", "", "", "", false)
	if err := llm.Validate(); err != nil {
		return nil, err
	}
	if llm.Enabled() {
		byoLLM = uiaudit.NewBYOLLMAuditor(llm)
	}
	graph, err := uiaudit.Run(ctx, uiaudit.RunConfig{
		BYOLLM: byoLLM,
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL:    devstate.URL(s.Addr),
			ProjectDir: root,
			MCPKey:     devstate.Proof(b.dir, s.AppPID),
			AsUser:     as,
			Pages:      pages,
		},
		IncludeA11y:      includeA11y,
		LocalNeural:      localNeural,
		RuleSet:          ruleSet,
		TasteProfileSpec: tasteProfile,
	})
	if err != nil {
		return nil, err
	}
	return devstate.Answer(graph, devstate.Section{Title: "report", Text: uiaudit.FormatReport(graph)})
}
