package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/headlesspreview"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var guideWorkspaceSlice = store.New("guide").String("workspace", "Northwind")

var guideSeatsSlice = store.New("guide").Int("seats", 3)

var recipeGuides = map[string]componentGuide{
	"rpc-signal": {
		Use:     "Use Click to Update when a button click should run a server handler and push the returned value into one or more bound regions on the current page without a reload.",
		Notes:   "interactive.Post (and Get, Put, Patch, Delete) panics if path does not start with \"/\" and forwards the CSRF token automatically. Chain .OnSuccess(interactive.SetSignal(name)) to parse JSON or plain text into every matching [data-cui-signal] consumer. Use interactive.BindText for HTML-escaped text, interactive.BindHTML only for trusted server-rendered HTML, and interactive.BindAttr for allowlisted attributes. Add data-cui-flash-on-update for a reduced-motion-safe highlight, .OnSuccess(interactive.AfterText(...), interactive.AfterDisable()) for one-shot buttons, and .OnErrorToast(title) to surface non-2xx JSON {\"error\":\"...\"} failures. Register the RPC route yourself with fwApp.Router().Post(path, h); raw RPC paths are not auto-registered, and the HTTP response (never SSE) confirms the caller's action.",
		Symbols: []string{"interactive.Post", "interactive.OnClick", "interactive.SetSignal", "interactive.BindText", "interactive.AfterText", "interactive.AfterDisable"},
		Related: []string{"rpc-form-signal", "rpc-open-widget", "rpc-navigate", "signal-store"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Server value into bound consumers",
				Description: "Each click POSTs to /__site/interactive/counter and writes the JSON count into two BindText consumers with a flash highlight.",
				Demo:        exampleRPCSignalFanout,
				Source:      []string{"exampleRPCSignalFanout"},
			},
			{
				ID:          "one-shot",
				Title:       "One-shot commit and error toast",
				Description: "Contrasts a one-shot button that updates its label and disables on 2xx with a failing POST that fires an error toast without overwriting the signal.",
				Demo:        exampleRPCSignalOutcome,
				Source:      []string{"exampleRPCSignalOutcome"},
			},
		},
	},
	"rpc-open-widget": {
		Use:     "Use Click to Open Popup when a server handler must accept an action before revealing a confirmation modal, detail drawer, or bottom sheet.",
		Notes:   "Mount the target overlay once at startup via widget.MountBuilder(r, preset.Modal(name).LabelledBy(headingID).Slot(\"body\", comp).Hidden()) (or preset.Drawer / preset.BottomSheet). The RPC handler only needs to return 2xx (204 No Content is enough). Chain .OnSuccess(interactive.OpenWidget(name)) to emit data-cui-rpc-open; the runtime loads the widgets module on demand and opens the dialog only on 2xx. On non-2xx the dialog stays closed—attach .OnErrorToast(title) so refusals are announced. While in flight, the trigger gets aria-busy=\"true\"; once open, the modal traps focus, closes on Escape or backdrop click, and returns focus to the trigger. When no server check is needed, use interactive.OpenOnClick instead.",
		Symbols: []string{"interactive.Post", "interactive.OpenWidget", "interactive.OnClick", "preset.Modal"},
		Related: []string{"modal", "drawer", "rpc-signal", "rpc-navigate"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Open on 2xx, stay closed on refusal",
				Description: "Primary POSTs to /__site/interactive/open-drawer (204) and opens demo-result-modal; secondary POSTs to /__site/interactive/error (500) and shows an error toast without opening it.",
				Demo:        exampleRPCOpenWidget,
				Source:      []string{"exampleRPCOpenWidget"},
			},
			{
				ID:          "confirm",
				Title:       "Confirm before running and opening",
				Description: "Chains WithConfirmDialog ahead of the RPC so Cancel aborts with no request and Publish runs the server check before opening the modal.",
				Demo:        exampleRPCOpenWidgetConfirm,
				Source:      []string{"exampleRPCOpenWidgetConfirm"},
			},
		},
	},
	"rpc-form-signal": {
		Use:     "Use Submit Without Reload when an inline form should post fields asynchronously, keep scroll position and surrounding UI intact, and display either the server's confirmation or validation errors.",
		Notes:   "Wrap a <form> with interactive.OnSubmit(form, interactive.Post(path).OnSuccess(interactive.SetSignal(name), interactive.ResetForm())). Non-multipart forms serialize to JSON keyed by each control's name attribute (not id). Guard handlers with http.MaxBytesReader and handler.DecodeStrict. On non-2xx (400, 422, 500), ResetForm is skipped so typed input stays in place, and the runtime demand-loads formerrors: a {\"error\":\"...\",\"fields\":{\"name\":[\"...\"]}} envelope marks matching fields aria-invalid=\"true\", renders inline error text, moves focus to the first invalid control, and announces via #cui-form-errors; plain errors without matching fields fall back to an error toast. Use BindText for user-echoed strings and BindHTML only for trusted server HTML.",
		Symbols: []string{"interactive.OnSubmit", "interactive.Post", "interactive.SetSignal", "interactive.ResetForm", "interactive.BindText"},
		Related: []string{"form", "rpc-signal", "validationsummary", "optimisticinlineedit"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Inline submit with text signal and reset",
				Description: "Serializes the message field as JSON to /__site/interactive/submit, writes the reply into a BindText status node, and clears the input on 2xx.",
				Demo:        exampleRPCFormSignal,
				Source:      []string{"exampleRPCFormSignal"},
			},
			{
				ID:          "invalid",
				Title:       "Invalid response keeps input in place",
				Description: "Submits to /__site/optimistic/edit/fail (422) so the runtime preserves the entered value, skips ResetForm, and surfaces the refusal without reloading.",
				Demo:        exampleRPCFormSignalInvalid,
				Source:      []string{"exampleRPCFormSignalInvalid"},
			},
		},
	},
	"rpc-navigate": {
		Use:     "Use Redirect After Action when a server mutation must succeed before transitioning to another screen through the client router.",
		Notes:   "Chain .OnSuccess(interactive.Navigate(path)) on interactive.Post(path) to emit data-cui-rpc-navigate. On 2xx, the runtime evicts the current route from the screen cache and calls the SPA navigator with cache bypass (never location.href) so Back fetches fresh state. Chain .OnSuccessToast(title) to fire a toast right before navigation; because the toast stack lives outside <main>, it survives the swap. On non-2xx, Navigate never runs and the reader stays on the page—pair .OnErrorToast(title) to show the refusal. Use server-side ui.InvalidateScreens(w, routes...) to evict other stale routes, or interactive.PushState(path) to update the URL without fetching.",
		Symbols: []string{"interactive.Post", "interactive.Navigate", "interactive.PushState", "InvalidateScreens"},
		Related: []string{"rpc-signal", "rpc-open-widget", "link", "toast"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Navigate on 2xx, stay put on error",
				Description: "Primary POSTs to /__site/interactive/navigate (204), fires a toast that survives the swap, and transitions to /components/rpc-signal; secondary POSTs to /__site/interactive/error (500) and remains on this page.",
				Demo:        exampleRPCNavigate,
				Source:      []string{"exampleRPCNavigate"},
			},
			{
				ID:          "confirm",
				Title:       "Confirm before mutating and redirecting",
				Description: "Gates an irreversible action behind WithConfirmDialog before posting and transitioning to /components/button on 2xx.",
				Demo:        exampleRPCNavigateConfirm,
				Source:      []string{"exampleRPCNavigateConfirm"},
			},
		},
	},
	"optimisticinlineedit": {
		Use:     "Use Optimistic Inline Edit when a save action should acknowledge immediately on click while rolling back cleanly if the server rejects validation or authorization.",
		Notes:   "ui.OptimisticAction requires Endpoint, IdleLabel, and SuccessLabel (Method defaults to POST). Clicking flips data-state to pending with aria-busy=\"true\" (never disabled, preserving keyboard focus) and ignores duplicate clicks. A 2xx response commits data-state=\"committed\"; a non-2xx response enters data-state=\"error\" (shake animation suppressed under prefers-reduced-motion: reduce), announces FailedText, and reverts to idle after ~600ms. OptimisticAction is fire-and-forget and does not serialize sibling inputs—to send edited field values, submit a form with interactive.OnSubmit. Always return 4xx (such as 422 or 403, never a redirect) on server refusal.",
		Symbols: []string{"OptimisticAction", "OptimisticActionConfig", "interactive.OnSubmit"},
		Related: []string{"optimisticaction", "toggleaction", "rpc-form-signal", "optimisticslow"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Commit vs. reject and restore label",
				Description: "Commit edit succeeds against /__site/optimistic/edit/ok (204); Reject edit hits /__site/optimistic/edit/fail (422), shakes, announces FailedText, and restores the idle label.",
				Demo:        exampleOptimisticInlineEditRollback,
				Source:      []string{"exampleOptimisticInlineEditRollback"},
			},
			{
				ID:          "form",
				Title:       "Send edited field text through a form RPC",
				Description: "Pairs a TextField with interactive.OnSubmit to POST the edited value to /__site/interactive/submit and update a bound summary alongside a local reset.",
				Demo:        exampleOptimisticInlineEditForm,
				Source:      []string{"exampleOptimisticInlineEditForm"},
			},
		},
	},
	"optimisticcreate": {
		Use:     "Use Optimistic Create when adding a record should append on the server and reconcile the list region with authoritative server-rendered HTML carrying real IDs.",
		Notes:   "Wire the add control with interactive.OnClick(btn, interactive.Post(path).OnSuccess(interactive.SetSignal(listSignal))) and wrap the list with interactive.BindHTML(container, listSignal). The server appends the row with a real ID and returns text/html for the updated list; on 2xx the runtime replaces innerHTML and evicts the page cache so Back/Reload stays consistent. On non-2xx, the runtime writes an error object to the signal and BindHTML ignores non-string values so existing rows stay intact; pair .OnErrorToast(title) to surface the failure. For pre-fetch placeholder rows, mint a non-interactive client temp:<id> in a registered behavior and replace it from the HTTP response rather than waiting on SSE.",
		Symbols: []string{"interactive.OnClick", "interactive.Post", "interactive.SetSignal", "interactive.BindHTML"},
		Related: []string{"optimisticdelete", "rpc-signal", "optimisticinlineedit", "sortablelist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Append and reconcile authoritative list HTML",
				Description: "POSTs to /__site/optimistic/create and swaps the server's authoritative list markup into a BindHTML region.",
				RenderCtx:   exampleOptimisticCreate,
				Source:      []string{"exampleOptimisticCreate"},
			},
			{
				ID:          "failure",
				Title:       "Failed create preserves existing rows",
				Description: "POSTs to /__site/optimistic/edit/fail (422): BindHTML ignores the error object so current rows stay intact while OnErrorToast announces the refusal.",
				Demo:        exampleOptimisticCreateFailure,
				Source:      []string{"exampleOptimisticCreateFailure"},
			},
		},
	},
	"optimisticdelete": {
		Use:     "Use Optimistic Delete + Confirm when removing a record requires explicit confirmation, authoritative list replacement on 2xx, and safe recovery if the server refuses.",
		Notes:   "Two confirmation patterns are available: interactive.Action.WithConfirmDialog uses the built-in <template data-cui-confirm-dialog> (role=\"alertdialog\", Cancel focused by default, Escape and backdrop abort without a request, focus returns to the trigger); ui.ConfirmAction returns a (trigger, *widget.Builder) pair mounted once at startup via widget.MountBuilder(r, modal) when a custom per-row modal is needed (SuccessSignal must match ^[A-Za-z0-9_-]+$). Point the signal at an interactive.BindHTML list region: 2xx swaps in the shorter server list, while 4xx/5xx leaves the list untouched because BindHTML ignores non-string error objects. For soft deletes with Undo, chain .OnSuccessToast(\"Deleted\").OnSuccessToastAction(\"Undo\", restoreAction).",
		Symbols: []string{"ConfirmAction", "ConfirmActionConfig", "interactive.BindHTML"},
		Related: []string{"confirmaction", "optimisticcreate", "modal", "toast"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Cancel, confirm, and reconcile on 2xx",
				Description: "Gates /__site/optimistic/delete?id=n3 behind WithConfirmDialog so Cancel or Escape sends no request and Confirm swaps in the shorter server list.",
				RenderCtx:   exampleOptimisticDeleteConfirm,
				Source:      []string{"exampleOptimisticDeleteConfirm"},
			},
			{
				ID:          "failure",
				Title:       "Refused delete recovers without dropping rows",
				Description: "Confirming posts to /__site/optimistic/delete/fail?id=n1 (422): BindHTML skips the swap so the row stays intact and OnErrorToast announces the failure.",
				Demo:        exampleOptimisticDeleteFailure,
				Source:      []string{"exampleOptimisticDeleteFailure"},
			},
		},
	},
	"optimisticslow": {
		Use:     "Use Optimistic Slow + Failure when mutations face network latency or transient errors and need clear pending feedback, rollback on failure, and a shell-level connectivity banner.",
		Notes:   "While pending, ui.OptimisticAction sets data-state=\"pending\" and aria-busy=\"true\" without disabling the button (keeping keyboard focus intact) and ignores duplicate clicks. On 2xx it commits; on 4xx/5xx or network loss it enters data-state=\"error\" (shake suppressed under prefers-reduced-motion: reduce), announces FailedText, and returns to idle after ~600ms so the user can retry manually. Optimistic controls never auto-retry—use battery/queue plus an Idempotency-Key header for durable retries. Mount ui.NetworkRetryBanner once in the app shell with a required HealthEndpoint (returns 2xx when healthy); it stays hidden until offline and probes HealthEndpoint when the user clicks Retry.",
		Symbols: []string{"OptimisticAction", "NetworkRetryBanner", "NetworkRetryBannerConfig"},
		Related: []string{"optimisticaction", "networkretrybanner", "optimisticinlineedit", "spinner"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Delayed commit vs. failed save with retry",
				Description: "Save (500ms) stays aria-busy until /__site/optimistic/slow answers 204; Save (422) shakes, announces FailedText, and reverts to idle so the user can retry.",
				Demo:        exampleOptimisticSlowAndRetry,
				Source:      []string{"exampleOptimisticSlowAndRetry"},
			},
			{
				ID:          "offline-banner",
				Title:       "Shell-level NetworkRetryBanner wiring",
				Description: "Configures NetworkRetryBanner against /__site/livedash/health (204); the banner stays hidden until connectivity fails.",
				Demo:        exampleOptimisticNetworkBanner,
				Source:      []string{"exampleOptimisticNetworkBanner"},
			},
		},
	},
	"signal-store": {
		Use:     "Use Signal Store when one server-seeded or client-mutated value needs to fan out across multiple consumers on a page—or across SPA navigations—without extra server requests.",
		Notes:   "Declare slices with store.New(namespace).String/Int/Bool(name, default) or store.JSON[T](s, name, default). Re-declaring the same name with an identical default is idempotent; a different default panics. Names allow letters, digits, '.', '_', '-' (route.* and reserved prototype keys panic). Slices are page-scoped by default (seeded on referencing pages, reset on navigation, restored on Back/Forward); call .Global() to persist across SPA navigations. Seed per-request values in Load(ctx) with slice.Seed(ctx, v) and pass that ctx to Bind (escaped text), BindAttr (safe attribute sync), or BindHTML (trusted HTML only). Mutate via interactive.SetLocal/IncLocal/ToggleLocal or slice.Publish(action); derive values with store.Computed and reducers loaded via uihost.WithExtraScripts after runtime.js.",
		Symbols: []string{"store.New", "store.Slice", "store.Computed", "interactive.SetLocal"},
		Related: []string{"counter", "toggle", "rpc-signal", "signal-animate"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "One producer, two consumers, and a reset",
				Description: "Declares guide.workspace, lets producer buttons switch or reset to Default(), and updates two independent Bind consumers client-side.",
				RenderCtx:   exampleSignalStoreFanout,
				Source:      []string{"guideWorkspaceSlice", "exampleSignalStoreFanout"},
			},
			{
				ID:          "counter",
				Title:       "Numeric slice shared by Counter and a consumer",
				Description: "Shares a typed Int slice (guide.seats) between ui.Counter, a bound summary readout, and a Reset button.",
				RenderCtx:   exampleSignalStoreCounter,
				Source:      []string{"guideSeatsSlice", "exampleSignalStoreCounter"},
			},
		},
	},
	"signal-animate": {
		Use:     "Use Signal Animate when a signal change should add or remove a CSS class on one or more target elements so your owned stylesheet drives transitions without hand-written JS.",
		Notes:   "interactive.AnimateOnSignal(el, signalName, cssClass) emits data-cui-animate-signal and data-cui-animate-class (panicking on empty arguments or reserved prototype keys). The runtime demand-loads animate.js, applies initial state on mount, adds cssClass for truthy values (anything other than \"\", \"false\", \"0\", false, null, undefined), removes it for falsy values, and tears down listeners on SPA navigation or DOM detach. One signal can drive multiple targets plus a BindText readout. AnimateOnSignal only toggles the class—define transition rules in your app's owned stylesheet (style.Contribute) and disable transitions when the reader prefers reduced motion.",
		Symbols: []string{"interactive.AnimateOnSignal", "interactive.ToggleLocal", "SignalToggle"},
		Related: []string{"scroll-reveal", "signal-store", "toggle", "collapsible"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "One signal driving two targets and a readout",
				Description: "ToggleLocal flips guide-panel-active, toggling classes on two AnimateOnSignal targets while BindText mirrors the signal state.",
				Demo:        exampleSignalAnimateTargets,
				Source:      []string{"exampleSignalAnimateTargets"},
			},
			{
				ID:          "switch",
				Title:       "Switch-driven animation with aria-checked",
				Description: "Pairs ui.SignalToggle with AnimateOnSignal so the control exposes role=switch and aria-checked alongside the animated target.",
				Demo:        exampleSignalAnimateSwitch,
				Source:      []string{"exampleSignalAnimateSwitch"},
			},
		},
	},
	"scroll-reveal": {
		Use:     "Use Scroll Reveal when below-the-fold sections or cards should animate into view once as the reader scrolls, while staying visible without JavaScript and still under reduced motion.",
		Notes:   "interactive.Reveal(el, animationType) emits data-cui-reveal and attaches the built-in cui-reveal stylesheet; animationType defaults to \"fade-in\" and also supports \"fade-up\", \"slide-left\", and \"slide-right\". reveal.js loads on demand: elements already in the viewport on initial paint get .cui-revealed immediately with no blink, while below-the-fold elements get .cui-hidden and reveal once via IntersectionObserver (threshold 0.1). Readers who prefer reduced motion see the content immediately. Without JavaScript, .cui-hidden is never added so SSR content renders at full opacity.",
		Symbols: []string{"interactive.Reveal"},
		Related: []string{"signal-animate", "card", "box", "animatedcounter"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Built-in reveal variants",
				Description: "Applies fade-up, fade-in, slide-left, and slide-right with interactive.Reveal; cards in view stay visible on first paint and cards below reveal once on scroll.",
				Demo:        exampleScrollRevealVariants,
				Source:      []string{"exampleScrollRevealVariants"},
			},
			{
				ID:          "resilience",
				Title:       "Reduced motion and no-script resilience",
				Description: "Wraps a standard SSR Card with interactive.Reveal: without JS or under prefers-reduced-motion: reduce, the card renders immediately at full opacity.",
				Demo:        exampleScrollRevealResilience,
				Source:      []string{"exampleScrollRevealResilience"},
			},
		},
	},
}

func exampleRPCSignalFanout() render.HTML {
	trigger := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-rpc-fanout-btn",
			Label:   "Increment on server",
			Variant: ui.ButtonPrimary,
		}),
		interactive.Post("/__site/interactive/counter").
			OnSuccess(interactive.SetSignal("guide-rpc-count")),
	)
	primary := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":                       "guide-rpc-count-primary",
			"data-cui-flash-on-update": "",
			"role":                     "status",
			"aria-live":                "polite",
		}, render.Text("0")),
		"guide-rpc-count",
	)
	mirror := interactive.BindText(
		render.Tag("span", map[string]string{
			"id": "guide-rpc-count-mirror",
		}, render.Text("0")),
		"guide-rpc-count",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			trigger,
			html.Paragraph(html.TextConfig{}, render.Text("Returned value: "), primary),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			html.Paragraph(html.TextConfig{}, render.Text("Second consumer bound to the same signal: "), mirror),
		),
	)
}

func exampleRPCSignalOutcome() render.HTML {
	oneShot := ui.Button(ui.ButtonConfig{
		ID:      "guide-rpc-oneshot-btn",
		Label:   "Count once",
		Variant: ui.ButtonPrimary,
		ExtraAttrs: interactive.Post("/__site/interactive/counter").
			OnSuccess(
				interactive.SetSignal("guide-rpc-oneshot"),
				interactive.AfterText("Counted"),
				interactive.AfterDisable(),
			).Attrs(),
	})
	failBtn := ui.Button(ui.ButtonConfig{
		ID:      "guide-rpc-error-btn",
		Label:   "Trigger 500 error",
		Variant: ui.ButtonSecondary,
		ExtraAttrs: interactive.Post("/__site/interactive/error").
			OnErrorToast("Counter request failed").Attrs(),
	})
	out := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":        "guide-rpc-oneshot-out",
			"role":      "status",
			"aria-live": "polite",
		}, render.Text("Idle")),
		"guide-rpc-oneshot",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{}, oneShot, failBtn),
		html.Paragraph(html.TextConfig{}, render.Text("Committed result: "), out),
	)
}

func exampleRPCOpenWidget() render.HTML {
	openOnOK := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-open-widget-ok",
			Label:   "Run action and open modal",
			Variant: ui.ButtonPrimary,
		}),
		interactive.Post("/__site/interactive/open-drawer").
			OnSuccess(interactive.OpenWidget("demo-result-modal")),
	)
	stayClosedOnErr := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-open-widget-fail",
			Label:   "Simulate 500 refusal",
			Variant: ui.ButtonSecondary,
		}),
		interactive.Post("/__site/interactive/error").
			OnSuccess(interactive.OpenWidget("demo-result-modal")).
			OnErrorToast("Server refused action"),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{}, openOnOK, stayClosedOnErr),
		html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("Only a 2xx response opens the mounted demo-result-modal; a 500 keeps it closed and shows an error toast."))),
	)
}

func exampleRPCOpenWidgetConfirm() render.HTML {
	btn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-open-widget-confirm",
			Label:   "Publish and show summary",
			Variant: ui.ButtonSecondary,
		}),
		interactive.Post("/__site/interactive/open-drawer").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Publish draft?",
				Message: "The server confirms the publish before opening the summary modal.",
				Accept:  "Publish",
			}).
			OnSuccess(interactive.OpenWidget("demo-result-modal")),
	)
	return ui.Cluster(ui.ClusterConfig{}, btn)
}

func exampleRPCFormSignal() render.HTML {
	form := interactive.OnSubmit(
		render.Tag("form", map[string]string{"id": "guide-rpc-form-ok"},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignEnd},
				ui.TextField(ui.TextFieldConfig{
					ID:          "guide-rpc-form-message",
					Name:        "message",
					Label:       "Status note",
					Placeholder: "Deployed build 42",
					Required:    true,
				}),
				ui.Button(ui.ButtonConfig{
					ID:      "guide-rpc-form-submit",
					Label:   "Send note",
					Variant: ui.ButtonPrimary,
					Type:    "submit",
				}),
			),
		),
		interactive.Post("/__site/interactive/submit").
			OnSuccess(
				interactive.SetSignal("guide-rpc-form-reply"),
				interactive.ResetForm(),
			),
	)
	reply := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":        "guide-rpc-form-reply-out",
			"role":      "status",
			"aria-live": "polite",
		}, render.Text("Waiting for submission")),
		"guide-rpc-form-reply",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		form,
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			html.Paragraph(html.TextConfig{}, render.Text("Server reply: "), reply),
		),
	)
}

func exampleRPCFormSignalInvalid() render.HTML {
	form := interactive.OnSubmit(
		render.Tag("form", map[string]string{"id": "guide-rpc-form-invalid"},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.TextField(ui.TextFieldConfig{
					ID:       "guide-rpc-form-invalid-input",
					Name:     "message",
					Label:    "Reserved slug",
					Value:    "admin",
					Help:     "Submitting posts to a 422 handler; your input stays in place and the refusal is surfaced.",
					Required: true,
				}),
				ui.Cluster(ui.ClusterConfig{},
					ui.Button(ui.ButtonConfig{
						ID:      "guide-rpc-form-invalid-submit",
						Label:   "Submit invalid (422)",
						Variant: ui.ButtonSecondary,
						Type:    "submit",
					}),
				),
			),
		),
		interactive.Post("/__site/optimistic/edit/fail").
			OnSuccess(
				interactive.SetSignal("guide-rpc-form-invalid-reply"),
				interactive.ResetForm(),
			),
	)
	out := interactive.BindHTML(
		render.Tag("div", map[string]string{
			"id":        "guide-rpc-form-invalid-out",
			"role":      "status",
			"aria-live": "polite",
		}),
		"guide-rpc-form-invalid-reply",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM}, form, out)
}

func exampleRPCNavigate() render.HTML {
	okBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-rpc-nav-ok",
			Label:   "Complete and open Click to Update",
			Variant: ui.ButtonPrimary,
		}),
		interactive.Post("/__site/interactive/navigate").
			OnSuccessToast("Action completed").
			OnSuccess(interactive.Navigate("/components/rpc-signal")),
	)
	failBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-rpc-nav-fail",
			Label:   "Fail action (stay on page)",
			Variant: ui.ButtonSecondary,
		}),
		interactive.Post("/__site/interactive/error").
			OnErrorToast("Navigation aborted").
			OnSuccess(interactive.Navigate("/components/rpc-signal")),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{}, okBtn, failBtn),
		html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("Use your browser Back button to return after a successful SPA transition."))),
	)
}

func exampleRPCNavigateConfirm() render.HTML {
	btn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-rpc-nav-confirm",
			Label:   "Archive and go to Button",
			Variant: ui.ButtonDanger,
		}),
		interactive.Post("/__site/interactive/navigate").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Archive record?",
				Message: "After the server confirms, you will be redirected to /components/button.",
				Accept:  "Archive",
				Danger:  true,
			}).
			OnSuccessToast("Record archived").
			OnSuccess(interactive.Navigate("/components/button")),
	)
	return ui.Cluster(ui.ClusterConfig{}, btn)
}

func exampleOptimisticInlineEditRollback() render.HTML {
	field := ui.TextField(ui.TextFieldConfig{
		ID:    "guide-opt-edit-label",
		Name:  "label",
		Label: "Workspace label",
		Value: "Northwind Ops",
		Help:  "Try Reject edit (422) to watch the button flip optimistically, shake, announce FailedText, and revert.",
	})
	acceptBtn := ui.OptimisticAction(ui.OptimisticActionConfig{
		ID:           "guide-opt-edit-ok",
		Endpoint:     "/__site/optimistic/edit/ok",
		IdleLabel:    "Commit edit",
		SuccessLabel: "Saved",
		Variant:      ui.ButtonPrimary,
	})
	rejectBtn := ui.OptimisticAction(ui.OptimisticActionConfig{
		ID:           "guide-opt-edit-fail",
		Endpoint:     "/__site/optimistic/edit/fail",
		IdleLabel:    "Reject edit (422)",
		SuccessLabel: "Saving…",
		FailedText:   "Edit rejected: prior value restored.",
		Variant:      ui.ButtonSecondary,
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		field,
		ui.Cluster(ui.ClusterConfig{}, acceptBtn, rejectBtn),
	)
}

func exampleOptimisticInlineEditForm() render.HTML {
	form := interactive.OnSubmit(
		render.Tag("form", map[string]string{"id": "guide-opt-inline-form"},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignEnd},
				ui.TextField(ui.TextFieldConfig{
					ID:       "guide-opt-inline-input",
					Name:     "message",
					Label:    "Editable summary",
					Value:    "Initial draft",
					Required: true,
				}),
				ui.Button(ui.ButtonConfig{
					ID:      "guide-opt-inline-save",
					Label:   "Save text",
					Variant: ui.ButtonPrimary,
					Type:    "submit",
				}),
			),
		),
		interactive.Post("/__site/interactive/submit").
			OnSuccess(interactive.SetSignal("guide-opt-inline-value")),
	)
	resetBtn := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-opt-inline-reset",
			Label:   "Restore initial value",
			Variant: ui.ButtonGhost,
		}),
		"guide-opt-inline-value",
		"Initial draft",
	)
	saved := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":        "guide-opt-inline-out",
			"role":      "status",
			"aria-live": "polite",
		}, render.Text("Initial draft")),
		"guide-opt-inline-value",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		form,
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			html.Paragraph(html.TextConfig{}, render.Text("Current value: "), saved),
			resetBtn,
		),
	)
}

func exampleOptimisticCreate(ctx context.Context) render.HTML {
	sess := demoStateRead(ctx)
	sess.mu.Lock()
	initial := gallery.RenderOptimisticCreateList(sess.createNotes)
	sess.mu.Unlock()
	addBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-opt-create-btn",
			Label:   "Append note on server",
			Variant: ui.ButtonPrimary,
		}),
		interactive.Post("/__site/optimistic/create").
			OnSuccess(interactive.SetSignal("opt-create-list")).
			OnErrorToast("Could not add note"),
	)
	listRegion := interactive.BindHTML(
		ui.Box(ui.BoxConfig{
			ID:       "guide-opt-create-region",
			Pad:      ui.BoxPadMD,
			Outlined: true,
		}, initial),
		"opt-create-list",
	)
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{}, addBtn),
			listRegion,
		),
	)
}

func exampleOptimisticCreateFailure() render.HTML {
	failBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-opt-create-fail-btn",
			Label:   "Try create (422 refusal)",
			Variant: ui.ButtonSecondary,
		}),
		interactive.Post("/__site/optimistic/edit/fail").
			OnSuccess(interactive.SetSignal("guide-opt-create-fail-list")).
			OnErrorToast("Create rejected"),
	)
	listRegion := interactive.BindHTML(
		ui.Box(ui.BoxConfig{
			ID:       "guide-opt-create-fail-region",
			Pad:      ui.BoxPadMD,
			Outlined: true,
		}, html.Paragraph(html.TextConfig{}, render.Text("Existing rows stay untouched when the server returns 422."))),
		"guide-opt-create-fail-list",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{}, failBtn),
		listRegion,
	)
}

func exampleOptimisticDeleteConfirm(ctx context.Context) render.HTML {
	sess := demoStateRead(ctx)
	sess.mu.Lock()
	initial := gallery.RenderOptimisticDeleteList(sess.deleteNotes)
	sess.mu.Unlock()
	delBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-opt-delete-confirm-btn",
			Label:   "Delete note n3",
			Variant: ui.ButtonDanger,
		}),
		interactive.Post("/__site/optimistic/delete?id=n3").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Delete note n3?",
				Message: "Cancel or Escape sends no request. Confirm deletes n3 and replaces the list region.",
				Accept:  "Delete note",
				Danger:  true,
			}).
			OnSuccess(interactive.SetSignal("opt-delete-list")).
			OnSuccessToast("Note deleted").
			OnErrorToast("Delete failed"),
	)
	listRegion := interactive.BindHTML(
		ui.Box(ui.BoxConfig{
			ID:       "guide-opt-delete-region",
			Pad:      ui.BoxPadMD,
			Outlined: true,
		}, initial),
		"opt-delete-list",
	)
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{}, delBtn),
			listRegion,
		),
	)
}

func exampleOptimisticDeleteFailure() render.HTML {
	failBtn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-opt-delete-fail-btn",
			Label:   `Delete "Ship the optimistic-ui cookbook" (422 failure)`,
			Variant: ui.ButtonSecondary,
		}),
		interactive.Post("/__site/optimistic/delete/fail?id=n1").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Delete protected note?",
				Message: "The server answers 422 so you can verify the list region stays intact.",
				Accept:  "Try delete",
				Danger:  true,
			}).
			OnSuccess(interactive.SetSignal("guide-opt-delete-fail-list")).
			OnErrorToast("Delete rejected"),
	)
	listRegion := interactive.BindHTML(
		ui.Box(ui.BoxConfig{
			ID:       "guide-opt-delete-fail-region",
			Pad:      ui.BoxPadMD,
			Outlined: true,
		}, gallery.RenderOptimisticCreateList(gallery.InitialOptimisticNotes)),
		"guide-opt-delete-fail-list",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{}, failBtn),
		listRegion,
	)
}

func exampleOptimisticSlowAndRetry() render.HTML {
	slowBtn := ui.OptimisticAction(ui.OptimisticActionConfig{
		ID:           "guide-opt-slow-ok",
		Endpoint:     "/__site/optimistic/slow",
		IdleLabel:    "Save (500ms delay)",
		SuccessLabel: "Saving…",
		Variant:      ui.ButtonPrimary,
	})
	retryBtn := ui.OptimisticAction(ui.OptimisticActionConfig{
		ID:           "guide-opt-slow-fail",
		Endpoint:     "/__site/optimistic/fail",
		IdleLabel:    "Save (422, then retry)",
		SuccessLabel: "Saving…",
		FailedText:   "Save failed. Press again to retry.",
		Variant:      ui.ButtonSecondary,
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{}, slowBtn, retryBtn),
		html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("During pending, aria-busy stays true and focus remains on the button while duplicate clicks are ignored."))),
	)
}

func exampleOptimisticNetworkBanner() render.HTML {
	banner := ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{
		ID:             "guide-opt-retry-banner",
		HealthEndpoint: "/__site/livedash/health",
		Title:          "Connection lost",
		Description:    "Pending saves roll back while offline. Check connection probes /__site/livedash/health.",
		RetryLabel:     "Check connection",
	})
	note := ui.Callout(ui.CalloutConfig{
		ID:      "guide-opt-retry-callout",
		Title:   "Hidden until connectivity drops",
		Variant: ui.StatusInfo,
	}, render.Text("NetworkRetryBanner stays hidden while online and reveals with role=alert when the SSE bus or window.__gofastr.networkStatus reports a failure."))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, banner, note)
}

func exampleSignalStoreFanout(ctx context.Context) render.HTML {
	workspace := guideWorkspaceSlice
	toContoso := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-store-contoso",
			Label:   "Switch to Contoso",
			Variant: ui.ButtonSecondary,
		}),
		workspace.Name(),
		"Contoso",
	)
	toFabrikam := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-store-fabrikam",
			Label:   "Switch to Fabrikam",
			Variant: ui.ButtonSecondary,
		}),
		workspace.Name(),
		"Fabrikam",
	)
	resetBtn := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-store-reset",
			Label:   "Reset to default",
			Variant: ui.ButtonGhost,
		}),
		workspace.Name(),
		workspace.Default(),
	)
	headerConsumer := workspace.Bind(ctx, "strong", map[string]string{
		"id": "guide-store-consumer-header",
	})
	summaryConsumer := workspace.Bind(ctx, "span", map[string]string{
		"id": "guide-store-consumer-summary",
	})
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{}, toContoso, toFabrikam, resetBtn),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
				ui.Stack(ui.StackConfig{Gap: ui.GapSM},
					html.Paragraph(html.TextConfig{}, render.Text("Header consumer: "), headerConsumer),
					html.Paragraph(html.TextConfig{}, render.Text("Summary consumer: "), summaryConsumer),
				),
			),
		),
	)
}

func exampleSignalStoreCounter(ctx context.Context) render.HTML {
	seats := guideSeatsSlice
	counter := ui.Counter(ui.CounterConfig{
		Slice: seats,
		Ctx:   ctx,
	})
	resetBtn := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-store-seats-reset",
			Label:   "Reset to 3",
			Variant: ui.ButtonGhost,
		}),
		seats.Name(),
		"3",
	)
	readout := seats.Bind(ctx, "strong", map[string]string{
		"id": "guide-store-seats-readout",
	})
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter}, counter, resetBtn),
			html.Paragraph(html.TextConfig{}, render.Text("Bound seat count: "), readout),
		),
	)
}

func exampleSignalAnimateTargets() render.HTML {
	const sig = "guide-anim-active"
	toggleBtn := interactive.ToggleLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-anim-toggle-btn",
			Label:   "Toggle signal",
			Variant: ui.ButtonSecondary,
		}),
		sig,
	)
	resetBtn := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-anim-reset-btn",
			Label:   "Reset off",
			Variant: ui.ButtonGhost,
		}),
		sig,
		"false",
	)
	stateOut := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":        "guide-anim-state-out",
			"role":      "status",
			"aria-live": "polite",
		}, render.Text("false")),
		sig,
	)
	targetA := interactive.AnimateOnSignal(
		html.Div(html.DivConfig{ID: "guide-anim-target-a", Class: headlesspreview.Style.AnimCard()},
			html.Strong(html.TextConfig{}, render.Text("Release notes drawer")),
			html.Paragraph(html.TextConfig{}, render.Text("Elevates and highlights when the signal turns on.")),
		),
		sig,
		"is-open",
	)
	targetB := interactive.AnimateOnSignal(
		html.Div(html.DivConfig{ID: "guide-anim-target-b", Class: headlesspreview.Style.AnimCard()},
			html.Strong(html.TextConfig{}, render.Text("Linked summary card")),
			html.Paragraph(html.TextConfig{}, render.Text("Reacts in sync to the same client signal without a network request.")),
		),
		sig,
		"is-highlighted",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			toggleBtn,
			resetBtn,
			html.Paragraph(html.TextConfig{}, render.Text("Signal: "), stateOut),
		),
		headlesspreview.Wrap(html.Div(html.DivConfig{Class: headlesspreview.Style.AnimGrid()}, targetA, targetB)),
	)
}

func exampleSignalAnimateSwitch() render.HTML {
	const sig = "guide-anim-switch"
	toggle := ui.SignalToggle(ui.SignalToggleConfig{
		SignalName: sig,
		Label:      "Highlight preview panel",
	})
	stateOut := interactive.BindText(
		render.Tag("strong", map[string]string{
			"id":        "guide-anim-switch-out",
			"role":      "status",
			"aria-live": "polite",
		}, render.Text("false")),
		sig,
	)
	panel := interactive.AnimateOnSignal(
		html.Div(html.DivConfig{ID: "guide-anim-switch-panel", Class: headlesspreview.Style.AnimCard()},
			html.Strong(html.TextConfig{}, render.Text("Deployment preview")),
			html.Paragraph(html.TextConfig{}, render.Text("Flip the switch above to animate this panel's active state.")),
		),
		sig,
		"is-shown",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			toggle,
			html.Paragraph(html.TextConfig{}, render.Text("Active: "), stateOut),
		),
		headlesspreview.Wrap(panel),
	)
}

func exampleScrollRevealVariants() render.HTML {
	fadeUp := interactive.Reveal(
		html.Div(html.DivConfig{ID: "guide-reveal-fade-up"},
			ui.Card(ui.CardConfig{
				Heading:      "Fade up",
				HeadingLevel: 4,
				Description:  "Subtle vertical lift as the card enters the viewport.",
				Variant:      ui.CardOutlined,
			}),
		),
		"fade-up",
	)
	fadeIn := interactive.Reveal(
		html.Div(html.DivConfig{ID: "guide-reveal-fade-in"},
			ui.Card(ui.CardConfig{
				Heading:      "Fade in",
				HeadingLevel: 4,
				Description:  "Pure opacity reveal without positional movement.",
				Variant:      ui.CardOutlined,
			}),
		),
		"fade-in",
	)
	slideLeft := interactive.Reveal(
		html.Div(html.DivConfig{ID: "guide-reveal-slide-left"},
			ui.Card(ui.CardConfig{
				Heading:      "Slide left",
				HeadingLevel: 4,
				Description:  "Glides in from the trailing edge once visible.",
				Variant:      ui.CardOutlined,
			}),
		),
		"slide-left",
	)
	slideRight := interactive.Reveal(
		html.Div(html.DivConfig{ID: "guide-reveal-slide-right"},
			ui.Card(ui.CardConfig{
				Heading:      "Slide right",
				HeadingLevel: 4,
				Description:  "Glides in from the leading edge once visible.",
				Variant:      ui.CardOutlined,
			}),
		),
		"slide-right",
	)
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD}, fadeUp, fadeIn, slideLeft, slideRight)
}

func exampleScrollRevealResilience() render.HTML {
	card := ui.Card(ui.CardConfig{
		ID:          "guide-reveal-resilient-card",
		Heading:     "Accessible by default",
		Description: "Stays visible without JavaScript and disables motion automatically when Reduced Motion is enabled.",
		Variant:     ui.CardOutlined,
	})
	return interactive.Reveal(html.Div(html.DivConfig{ID: "guide-reveal-resilient"}, card), "fade-in")
}
