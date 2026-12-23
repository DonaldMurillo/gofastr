package main

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// workflowView is what the page shows: a flow, and whether it runs. said is
// what an edit tells the reader.
type workflowView struct {
	flow
	Running bool
	said    string
}

// readWorkflow reads the query of an address. One without a flow is the first
// workflow, and one it cannot read is an error, never the first workflow.
func readWorkflow(query string) (workflowView, error) {
	q, err := url.ParseQuery(query)
	flows, runs := q["flow"], q["run"]
	if err != nil || len(flows) > 1 || len(runs) > 1 || (len(runs) == 1 && runs[0] != "1") {
		return workflowView{}, errNoFlow
	}
	if len(flows) == 0 {
		flows = []string{startFlow}
	}
	f, err := readFlow(flows[0])
	return workflowView{flow: f, Running: len(runs) == 1}, err
}

// withoutWires reads an address that ends where its wires should start. It is cut
// off there, or was made before String wrote noWires, and only the reader can tell:
// the page asks, and shows no board. The "~" says that no step is missing.
func withoutWires(query string) (workflowView, bool) {
	q, err := url.ParseQuery(query)
	if err != nil || !strings.HasSuffix(q.Get("flow"), "~") {
		return workflowView{}, false
	}
	q["flow"][0] += noWires
	v, err := readWorkflow(q.Encode())
	return v, err == nil && len(v.Steps) > 0
}

func (v workflowView) query() string {
	q := "?flow=" + v.String()
	if v.Running {
		q += "&run=1"
	}
	return q
}

// change is the action of one edit. Its path holds the flow it edits: the
// server keeps none. The reader sees why an edit is refused.
func (v workflowView) change(edit string) interactive.Action {
	return v.changeWith(edit, "", "")
}

// changeWith is change with one more value in the path.
func (v workflowView) changeWith(edit, name, value string) interactive.Action {
	path := "/__site/workflow/" + edit + v.query()
	if name != "" {
		path += "&" + name + "=" + url.QueryEscape(value)
	}
	return interactive.Get(path).OnSuccess(interactive.SetSignal("workflow")).OnErrorToast("")
}

func mountWorkflowDemo(r *router.Router) {
	for name, edit := range map[string]func(*workflowView, *http.Request) error{
		"move": moveStep, "connect": connectSteps, "add": addStep, "remove": removeStep, "cut": cutWire, "choose": chooseForStep,
		"tidy":  func(v *workflowView, _ *http.Request) error { v.tidy(); return nil },
		"run":   runOrders,
		"start": func(v *workflowView, _ *http.Request) error { *v = workflowView{flow: v.startAgain()}; return nil },
	} {
		r.Get("/__site/workflow/"+name, serveEdit(edit))
	}
}

// serveEdit answers an edit with the board that comes of it, and puts it in
// the page's address.
func serveEdit(edit func(*workflowView, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := readWorkflow(r.URL.RawQuery)
		if err == nil {
			err = oneEdit(r)
		}
		if err == nil {
			err = edit(&v, r)
		}
		if err != nil {
			var known *handler.Error
			if !errors.As(err, &known) {
				known = handler.Errorf(http.StatusUnprocessableEntity, "%s", sentence(err))
			}
			handler.WriteError(w, r, known)
			return
		}
		w.Header().Set("X-Gofastr-Push-State", "/examples/workflow"+v.query())
		if v.said != "" {
			ui.AddToastSuccess(w, v.said, "", 4000)
		}
		writeFragment(w, workflowRegion(r.Context(), v))
	}
}

// oneEdit refuses an edit without a flow, and one that says a thing twice, has a
// body, which can say it again, or a control character, where handler.Bind ends a
// value: the page writes none of these, and nothing says which one counts.
func oneEdit(r *http.Request) error {
	q := r.URL.Query()
	if !q.Has("flow") {
		return errNoFlow
	}
	if r.ContentLength != 0 {
		return errTwice
	}
	for _, values := range q {
		if len(values) > 1 || strings.ContainsFunc(values[0], unicode.IsControl) {
			return errTwice
		}
	}
	return nil
}

var errTwice = errors.New("that says two things at once")

func sentence(err error) string {
	text := err.Error()
	return strings.ToUpper(text[:1]) + text[1:] + "."
}

func moveStep(v *workflowView, r *http.Request) error {
	m, err := board.Moved(r)
	if err != nil {
		return err
	}
	s := v.step(idOf(m.Node))
	if s == nil {
		return errors.New("that step is gone")
	}
	s.X, s.Y = int(math.Round(m.X)), int(math.Round(m.Y))
	return nil
}

func connectSteps(v *workflowView, r *http.Request) error {
	w, err := board.Connected(r)
	if err != nil {
		return err
	}
	if w.In != "in" {
		return errors.New("nothing goes there")
	}
	return v.connect(wire{From: idOf(w.From), Out: w.Out, To: idOf(w.To)})
}

func addStep(v *workflowView, r *http.Request) error {
	id := 1
	for v.step(id) != nil {
		id++
	}
	x, y := v.place()
	if err := v.add(step{ID: id, Kind: r.URL.Query().Get("kind"), X: x, Y: y}); err != nil {
		return err
	}
	v.said = "Added " + v.name(id)
	return nil
}

func runOrders(v *workflowView, _ *http.Request) error {
	v.Running = !v.Running
	if v.Running {
		v.said = count(len(sampleOrders), "order") + " went through"
	}
	return nil
}

func removeStep(v *workflowView, r *http.Request) error {
	id := idOf(r.URL.Query().Get("step"))
	if v.step(id) == nil {
		return errors.New("that step is gone")
	}
	v.remove(id)
	return nil
}

func cutWire(v *workflowView, r *http.Request) error {
	i := idOf(r.URL.Query().Get("wire"))
	if i < 0 || i >= len(v.Wires) {
		return errors.New("that wire is gone")
	}
	v.Wires = slices.Delete(v.Wires, i, i+1)
	return nil
}

func chooseForStep(v *workflowView, r *http.Request) error {
	s := v.step(idOf(r.URL.Query().Get("step")))
	if s == nil {
		return errors.New("that step is gone")
	}
	kind, _ := kindOf(s.Kind)
	i := slices.Index(kind.Choices, r.URL.Query().Get("choice"))
	if i < 0 {
		return errors.New("that is not one of the choices")
	}
	s.Choice = i
	return nil
}

func workflowRegion(ctx context.Context, v workflowView) render.HTML {
	return ui.Stack(ui.StackConfig{}, workflowControls(v), workflowBoard(ctx, v))
}

func workflowBoard(ctx context.Context, v workflowView) render.HTML {
	cfg := board.Config{
		ID: "workflow-board", Label: "What happens to a new order", Ctx: ctx,
		Move: v.change("move"), Connect: v.change("connect"),
	}
	for _, s := range v.Steps {
		cfg.Nodes = append(cfg.Nodes, v.node(s))
	}
	var counts []int
	if v.Running {
		counts = v.run()
	}
	for i, w := range v.Wires {
		on := board.Wire{From: strconv.Itoa(w.From), Out: w.Out, To: strconv.Itoa(w.To), In: "in", Middle: v.cutButton(i)}
		if v.Running {
			on.Middle = ui.StatusBadge(ui.StatusBadgeConfig{Label: count(counts[i], "order")})
			if counts[i] > 0 {
				on.Color = canvas.Accent
			}
		}
		cfg.Wires = append(cfg.Wires, on)
	}
	return board.Render(cfg)
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

func (v workflowView) node(s step) board.Node {
	id := strconv.Itoa(s.ID)
	kind, _ := kindOf(s.Kind)
	n := board.Node{ID: id, Label: v.name(s.ID), Icon: ui.Icon(kind.Icon, ui.IconConfig{Size: "16"}), X: float64(s.X), Y: float64(s.Y), Body: v.settings(s, kind)}
	if !kind.First {
		n.In = []board.Port{{ID: "in"}}
	}
	for _, out := range kind.Outs {
		port := board.Port{ID: out}
		if len(kind.Outs) > 1 {
			port.Label = out
		}
		n.Out = append(n.Out, port)
	}
	return n
}

// settings is what a step holds: its choice and the button that removes the
// step.
func (v workflowView) settings(s step, kind stepKind) render.HTML {
	id := strconv.Itoa(s.ID)
	options := make([]ui.SelectOption, len(kind.Choices))
	for i, choice := range kind.Choices {
		options[i] = ui.SelectOption{Value: choice, Text: choice}
	}
	return interactive.LiveSearch(html.Div(html.DivConfig{},
		html.Input(html.InputConfig{Type: "hidden", Name: "step", Value: id}),
		ui.Select(ui.SelectConfig{
			ID: "step-" + id, Name: "choice", Label: kind.Ask, Options: options, Selected: kind.Choices[s.Choice],
			Action: ui.Button(ui.ButtonConfig{
				Label: "Remove " + v.name(s.ID), Icon: "trash", IconOnly: true, Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall,
				ExtraAttrs: v.changeWith("remove", "step", id).Attrs(),
			}),
		}),
	), v.change("choose"), 1)
}

func (v workflowView) cutButton(i int) render.HTML {
	return ui.Button(ui.ButtonConfig{
		Label: "Remove the wire from " + v.name(v.Wires[i].From) + " to " + v.name(v.Wires[i].To), Icon: "close", IconOnly: true, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall,
		ExtraAttrs: v.changeWith("cut", "wire", strconv.Itoa(i)).Attrs(),
	})
}

func workflowControls(v workflowView) render.HTML {
	items := make([]ui.MenuItem, len(stepKinds))
	for i, kind := range stepKinds {
		do := v.changeWith("add", "kind", kind.Name)
		items[i] = ui.MenuItem{Label: kind.Label, Icon: ui.Icon(kind.Icon, ui.IconConfig{}), Do: &do}
	}
	// The board gives the focus back to a control beside it by its ID.
	button := func(label, icon, edit string, variant ui.ButtonVariant) render.HTML {
		return ui.Button(ui.ButtonConfig{ID: "workflow-" + edit, Label: label, Icon: icon, Variant: variant, ExtraAttrs: v.change(edit).Attrs()})
	}
	run := button("Run 20 orders", "play", "run", ui.ButtonPrimary)
	if v.Running {
		run = button("Stop", "square", "run", ui.ButtonPrimary)
	}
	return ui.Cluster(ui.ClusterConfig{},
		run,
		ui.Menu(ui.MenuConfig{ID: "workflow-add", Label: "Add a step", Icon: "plus", Items: items}),
		button("Tidy up", "layout", "tidy", ui.ButtonSecondary),
		button("Start again", "rotate-ccw", "start", ui.ButtonGhost),
	)
}

// WorkflowScreen is the /examples/workflow page.
type WorkflowScreen struct {
	component.ContextOnly
}

// asked is the workflow in the address of the request, and its query.
func (*WorkflowScreen) asked(ctx context.Context) (v workflowView, query string, err error) {
	if r := app.RequestFromContext(ctx); r != nil {
		query = r.URL.RawQuery
	}
	v, err = readWorkflow(query)
	return v, query, err
}

func (s *WorkflowScreen) ScreenTitle(ctx context.Context) string {
	if _, _, err := s.asked(ctx); err != nil {
		return "No workflow at this address"
	}
	return "Workflow editor"
}
func (*WorkflowScreen) ScreenDescription(context.Context) string {
	return "A workflow editor written in Go: move the steps, connect them, change them and send 20 orders through."
}

// noWorkflow is the page of an address that is refused.
func noWorkflow(query string, why error) render.HTML {
	cfg := ui.EmptyStateConfig{
		Title: "This address holds no workflow that works here", Description: sentence(why), HeadingLevel: 1,
		Action: ui.LinkButton(ui.LinkButtonConfig{Label: "Open the first workflow", Href: "/examples/workflow"}),
	}
	if v, ok := withoutWires(query); ok {
		cfg.Description = "It says nothing about wires. It is an older link to a workflow that has none, or its end is missing."
		cfg.Action = ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyCenter},
			ui.LinkButton(ui.LinkButtonConfig{Label: "Open " + count(len(v.Steps), "step") + " without wires", Href: "/examples/workflow" + v.query()}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Open the first workflow", Href: "/examples/workflow", Variant: ui.ButtonSecondary}),
		)
	}
	return ui.EmptyState(cfg)
}

func (s *WorkflowScreen) RenderCtx(ctx context.Context) render.HTML {
	v, query, err := s.asked(ctx)
	if err != nil {
		app.SetStatus(ctx, http.StatusNotFound)
		return noWorkflow(query, err)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    "Workflow editor",
			Subtitle: "Drag a step by its title. Drag from the dot on its right to the next step. The server checks each change and the address holds the result, so Back undoes it.",
			Actions:  ui.LinkButton(ui.LinkButtonConfig{Label: "Read the docs", Href: "/docs/canvas#a-board-of-nodes-and-wires", Variant: ui.ButtonSecondary}),
		}),
		render.Tag("noscript", nil, ui.Callout(ui.CalloutConfig{Title: "You can look, but not change anything"}, render.Text("Changing the workflow needs JavaScript."))),
		html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": "workflow", "data-cui-signal-mode": "html"}}, workflowRegion(ctx, v)),
		guideCode("workflowBoard", "serveEdit", "connect"),
	)
}
