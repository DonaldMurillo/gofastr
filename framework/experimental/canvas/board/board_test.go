package board

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

func two() Config {
	return Config{ID: "b", Label: "Two steps",
		Nodes: []Node{
			{ID: "1", Label: "Ask", X: 10, Y: 20, Out: []Port{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}},
			{ID: "2", Label: "Answer <b>", X: -5, Y: math.NaN(), In: []Port{{ID: "in"}}},
		},
		Wires: []Wire{{From: "1", Out: "yes", To: "2", In: "in", Middle: "<i>m</i>"}},
	}
}

func checkHTML(t *testing.T, got string, has, lacks []string) {
	t.Helper()
	for _, s := range has {
		if !strings.Contains(got, s) {
			t.Errorf("missing %s in\n%s", s, got)
		}
	}
	for _, s := range lacks {
		if strings.Contains(got, s) {
			t.Errorf("unexpected %s", s)
		}
	}
}

func TestRender(t *testing.T) {
	t.Parallel()
	cfg := two()
	cfg.Nodes[1].X, cfg.Class, cfg.ExtraAttrs = -9000, "mine", html.Attrs{"data-x": "y", "data-fui-board": "no", "id": "no"}
	checkHTML(t, string(Render(cfg)), []string{
		`id="b"`, `mine`, `data-x="y"`, `aria-label="Two steps"`, `role="group"`, `{&quot;wires&quot;:[[&quot;1&quot;,&quot;yes&quot;,&quot;2&quot;,&quot;in&quot;]]`,
		`data-fui-board-at="10 20"`, `data-fui-board-at="-8000 0"`, string(canvas.TextSubtle), `Yes: Goes to Answer &lt;b&gt;<`,
		`aria-label="Ask to Answer &lt;b&gt;"`, `data-fui-board-middle="0"`, `<i>m</i>`,
	}, []string{"data-fui-board-grip", "data-fui-board-send", "data-fui-board-edit", `aria-pressed`, `data-fui-board="no"`})
	cfg.Move, cfg.Connect, cfg.Wires[0].Color = interactive.Post("/move"), interactive.Post("/connect"), canvas.Danger
	checkHTML(t, string(Render(cfg)), []string{
		string(canvas.Danger), `data-fui-board-grip`, `data-fui-board-edit=""`, `data-fui-board-send="move"`, `data-fui-board-send="connect"`,
		`data-cui-rpc="/connect"`, `aria-label="Connect Ask: Yes"`, `aria-label="To Answer &lt;b&gt;"`, `aria-describedby="b-help"`, `id="b-help"`, `aria-pressed="false"`,
	}, []string{string(canvas.TextSubtle)})
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no ID":                 {func(c *Config) { c.ID = "" }, "Config.ID is required"},
		"a space in the ID":     {func(c *Config) { c.ID = "my board" }, "Config.ID is required and has no spaces"},
		"no Label":              {func(c *Config) { c.Label = "" }, "Config.Label is required"},
		"no node ID":            {func(c *Config) { c.Nodes[0].ID = "" }, `node 0 has the ID ""`},
		"the same node ID":      {func(c *Config) { c.Nodes[1].ID = "1" }, `node 1 has the ID "1"`},
		"no node Label":         {func(c *Config) { c.Nodes[1].Label = "" }, `node "2" has no Label`},
		"no port ID":            {func(c *Config) { c.Nodes[1].In[0].ID = "" }, `port 0 of In of node "2" has the ID ""`},
		"the same port ID":      {func(c *Config) { c.Nodes[0].Out[1].ID = "yes" }, `port 1 of Out of node "1" has the ID "yes"`},
		"two ports and a Label": {func(c *Config) { c.Nodes[0].Out[1].Label = "" }, `port 1 of Out of node "1" has the Label ""`},
		"the same port Label":   {func(c *Config) { c.Nodes[0].Out[1].Label = "Yes" }, `port 1 of Out of node "1" has the Label "Yes"`},
		"from no port":          {func(c *Config) { c.Wires[0].Out = "in" }, `wire 0 starts at "in" of "1"`},
		"from no node":          {func(c *Config) { c.Wires[0].From = "3" }, `wire 0 starts at "yes" of "3"`},
		"to no port":            {func(c *Config) { c.Wires[0].In = "" }, `wire 0 ends at "" of "2"`},
		"move confirm":          {func(c *Config) { c.Move = interactive.Post("/m").WithConfirm("Sure?") }, "Config.Move cannot have WithConfirm"},
		"connect confirm":       {func(c *Config) { c.Connect = interactive.Post("/c").WithConfirm("Sure?") }, "Config.Connect cannot have WithConfirm"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got, _ := recover().(string); !strings.Contains(got, tc.want) {
					t.Errorf("panic %q, want %q", got, tc.want)
				}
			}()
			cfg := two()
			tc.change(&cfg)
			Render(cfg)
		})
	}
}

func checkRequest[T comparable](t *testing.T, fn func(*http.Request) (T, error), cases map[string]struct {
	method, body string
	want         T
}) {
	t.Helper()
	var zero T
	for name, tc := range cases {
		r := httptest.NewRequest(tc.method, "/?"+tc.body, nil)
		if tc.method != http.MethodGet {
			r = httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
		}
		got, err := fn(r)
		if got != tc.want || (err == nil) != (tc.want != zero) {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, tc.want)
		}
		if err != nil {
			w := httptest.NewRecorder()
			if handler.WriteError(w, nil, err); w.Code != http.StatusBadRequest {
				t.Errorf("%s: code %d %s", name, w.Code, w.Body)
			}
		}
	}
}

func TestMoved(t *testing.T) {
	t.Parallel()
	checkRequest(t, Moved, map[string]struct {
		method, body string
		want         Move
	}{
		"query": {"GET", "node=1&x=10&y=20.5", Move{"1", 10, 20.5}}, "JSON": {"POST", `{"node":"1","x":"10","y":"0"}`, Move{"1", 10, 0}},
		"numbers": {"POST", `{"node":"1","x":10,"y":-0.5}`, Move{"1", 10, -0.5}}, "edge": {"GET", "node=1&x=8000&y=0", Move{"1", 8000, 0}},
		"past": {"GET", "node=1&x=8001&y=0", Move{}}, "neg": {"GET", "node=1&x=-8000&y=0", Move{"1", -8000, 0}},
		"past neg": {"GET", "node=1&x=-8001&y=0", Move{}}, "no node": {"GET", "x=1&y=1", Move{}},
		"too low": {"GET", "node=1&x=0&y=8001", Move{}}, "no x": {"GET", "node=1&y=1", Move{}},
		"NaN": {"GET", "node=1&x=NaN&y=1", Move{}}, "Inf": {"POST", `{"node":"1","x":"1","y":"Inf"}`, Move{}},
		"bad": {"GET", "node=1&x=a&y=1", Move{}},
	})
}

func TestConnected(t *testing.T) {
	t.Parallel()
	w := Wire{From: "1", Out: "yes", To: "2", In: "in"}
	checkRequest(t, Connected, map[string]struct {
		method, body string
		want         Wire
	}{
		"query": {"GET", "from=1&out=yes&to=2&in=in", w}, "JSON": {"POST", `{"from":"1","out":"yes","to":"2","in":"in"}`, w},
		"bad JSON": {"POST", `{`, Wire{}}, "no from": {"GET", "out=yes&to=2&in=in", Wire{}}, "no to": {"GET", "from=1&out=yes&in=in", Wire{}},
	})
}

func TestABodyFollowsItsTitle(t *testing.T) {
	t.Parallel()
	cfg := two()
	cfg.Nodes[0].Icon, cfg.Nodes[0].Body = "<svg></svg>", render.HTML("<em>body</em>")
	got := string(Render(cfg))
	if icon, title, body := strings.Index(got, "<svg>"), strings.Index(got, ">Ask<"), strings.Index(got, "<em>"); icon < 0 || body < 0 || icon > body || title > body {
		t.Errorf("positions: icon=%d title=%d body=%d", icon, title, body)
	}
}
