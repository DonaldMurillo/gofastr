package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// fileInputCase is one row of testdata/file_inputs.json, which
// core/mcp.TestOpenAIFileBridgeGuards also runs through filebridge.js.
type fileInputCase struct {
	Label string `json:"label"`
	OK    bool   `json:"ok"`
	Args  any    `json:"args"`
}

func fileArgs(name, uri string) map[string]any {
	return map[string]any{"file": map[string]any{"name": name, "resourceUri": uri}}
}

func TestFileInputOpaque(t *testing.T) {
	raw, err := os.ReadFile("testdata/file_inputs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fileInputCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	const uri = "host-resource://opaque%2Ftoken"
	cases = append(cases,
		fileInputCase{"1024-byte name", true, fileArgs(strings.Repeat("a", 1024), uri)},
		fileInputCase{"1025-byte name", false, fileArgs(strings.Repeat("a", 1025), uri)},
		fileInputCase{"8192-byte URI", true, fileArgs("notes.md", "xy:"+strings.Repeat("a", 8189))},
		fileInputCase{"8193-byte URI", false, fileArgs("notes.md", "xy:"+strings.Repeat("a", 8190))},
		fileInputCase{"invalid UTF-8 name", false, fileArgs("notes\xff.md", uri)},
		fileInputCase{"invalid UTF-8 URI", false, fileArgs("notes.md", "host-resource://\xff")},
	)
	for _, c := range cases {
		args, _ := c.Args.(map[string]any)
		got, err := ParseFileInput(args)
		if (err == nil) != c.OK {
			t.Fatalf("%s: ok = %v, want %v", c.Label, err == nil, c.OK)
		}
		f, _ := args["file"].(map[string]any)
		if c.OK && (got.Name != f["name"] || got.ResourceURI != f["resourceUri"]) {
			t.Fatalf("%s: file input changed: %+v", c.Label, got)
		}
	}
}

func TestMentionsWireAndGate(t *testing.T) {
	s := mcp.NewServer()
	cfg := MentionsConfig{
		SearchTool: "parts.mentions", Gate: callerGate,
		Search: func(_ context.Context, query string) ([]Mention, error) {
			if query == "empty" {
				return nil, nil
			}
			return []Mention{{URI: "parts://item/bolt", Name: "Bolt", Title: "Hex bolt"}}, nil
		},
	}
	if err := RegisterMentions(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	discovery := wire(t, s, ctx, "server/discover", map[string]any{})
	assertJSON(t, discovery["capabilities"].(map[string]any)["extensions"].(map[string]any)["openai/mentions"], `{"searchTool":"parts.mentions"}`)
	got := call(t, s, ctx, cfg.SearchTool, map[string]any{"query": ""})
	assertJSON(t, got["structuredContent"], `{"items":[{"name":"Bolt","title":"Hex bolt","type":"resource_link","uri":"parts://item/bolt"}]}`)
	got = call(t, s, ctx, cfg.SearchTool, map[string]any{"query": "empty"})
	assertJSON(t, got["structuredContent"], `{"items":[]}`)
	list := wire(t, s, ctx, "tools/list", map[string]any{})
	tool := list["tools"].([]any)[0].(map[string]any)
	assertJSON(t, tool["_meta"], `{"ui":{"visibility":["app"]}}`)
	if tool["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatal("mention tool must be read-only")
	}
	if _, err := s.CallToolFor(context.Background(), cfg.SearchTool, map[string]any{"query": ""}); err == nil {
		t.Fatal("unauthorized search")
	}
	if _, err := s.CallToolFor(ctx, cfg.SearchTool, map[string]any{"query": strings.Repeat("x", 513)}); err == nil {
		t.Fatal("oversized query accepted")
	}
}

func TestMentionRejectsInvalidLinks(t *testing.T) {
	for _, uri := range []string{"", "relative/path", "javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,x", "vbscript:msgbox(1)", "blob:https://a.example/x", "file:///etc/passwd", "search-ms:query=x", "ms-settings:privacy"} {
		if _, err := mentionResult([]Mention{{URI: uri, Name: "test"}}); err == nil {
			t.Fatalf("invalid resource URI accepted: %q", uri)
		}
	}
	for _, uri := range []string{"cad://parts/hex-bolt", "https://example.com/doc"} {
		if _, err := mentionResult([]Mention{{URI: uri, Name: "test"}}); err != nil {
			t.Fatalf("valid resource URI refused: %q: %v", uri, err)
		}
	}
}

func mentionsFixture(tool string) MentionsConfig {
	return MentionsConfig{
		SearchTool: tool, Gate: callerGate,
		Search: func(context.Context, string) ([]Mention, error) { return nil, nil },
	}
}

func TestMentionsRefuseInvalidRegistration(t *testing.T) {
	s := mcp.NewServer()
	noGate := mentionsFixture("parts.mentions")
	noGate.Gate = nil
	if RegisterMentions(s, noGate) == nil {
		t.Fatal("mentions without a gate accepted")
	}
	noSearch := mentionsFixture("parts.mentions")
	noSearch.Search = nil
	if RegisterMentions(s, noSearch) == nil {
		t.Fatal("mentions without a search callback accepted")
	}
	padded := mentionsFixture(" parts.mentions")
	if RegisterMentions(s, padded) == nil {
		t.Fatal("padded search tool name accepted")
	}
	if s.HasTool("parts.mentions") || s.HasTool(" parts.mentions") {
		t.Fatal("refused registration left the tool registered")
	}
}

func TestMentionsRollBackOnDuplicateCapability(t *testing.T) {
	s := mcp.NewServer()
	if err := RegisterMentions(s, mentionsFixture("first.mentions")); err != nil {
		t.Fatal(err)
	}
	if RegisterMentions(s, mentionsFixture("second.mentions")) == nil {
		t.Fatal("second mentions capability accepted")
	}
	if s.HasTool("second.mentions") || !s.HasTool("first.mentions") {
		t.Fatal("duplicate capability did not roll back its search tool")
	}
}

func TestMentionResultBounds(t *testing.T) {
	valid := func(n int) []Mention {
		out := make([]Mention, n)
		for i := range out {
			out[i] = Mention{URI: fmt.Sprintf("parts://item/%d", i), Name: fmt.Sprintf("Part %d", i)}
		}
		return out
	}
	if _, err := mentionResult(valid(100)); err != nil {
		t.Fatalf("100 valid links refused: %v", err)
	}
	if _, err := mentionResult(valid(101)); err == nil {
		t.Fatal("101 valid links accepted")
	}
	for _, name := range []string{"", " ", " Bolt", "Bolt "} {
		if _, err := mentionResult([]Mention{{URI: "parts://item/bolt", Name: name}}); err == nil {
			t.Fatalf("blank or padded mention name accepted: %q", name)
		}
	}
}

func assertJSON(t *testing.T, actual any, expected string) {
	t.Helper()
	raw, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != expected {
		t.Fatalf("got %s; want %s", raw, expected)
	}
}

func TestEntrypointsWire(t *testing.T) {
	exts := []string{".json", ".tar.gz"}
	file := File(exts...)
	meta, err := Entrypoints(Global(), Thread(), file)
	if err != nil {
		t.Fatal(err)
	}
	exts[0] = ".changed"
	if file.Extensions[0] != ".json" {
		t.Fatal("File aliases its input")
	}
	file.Extensions[0] = ".changed"
	assertJSON(t, meta, `{"openai/ui":{"entrypoints":[{"type":"global"},{"type":"thread"},{"type":"file","extensions":[".json",".tar.gz"]}]}}`)
}

func TestInvalidEntrypoints(t *testing.T) {
	cases := [][]Entrypoint{
		nil, {Global(), Global()}, {{Type: "unknown"}},
		{{Type: "thread", Extensions: []string{".txt"}}},
		{File()}, {File("text/plain")}, {File(".")}, {File(".txt", ".TXT")},
		{File(".a/b")}, {File(".a b")}, {File(".txt,.json")},
	}
	for _, entries := range cases {
		if meta, err := Entrypoints(entries...); err == nil || meta != nil {
			t.Fatalf("accepted invalid entries: %v", entries)
		}
	}
}

func TestFileExtensionCharacters(t *testing.T) {
	cases := []struct{ name, ext string }{
		{"no leading dot", "json"},
		{"backslash", `.a\b`},
		{"asterisk", ".a*"},
		{"question mark", ".a?"},
		{"control", ".a\x00b"},
	}
	for _, c := range cases {
		if meta, err := Entrypoints(File(c.ext)); err == nil || meta != nil {
			t.Errorf("%s: accepted file extension %q", c.name, c.ext)
		}
	}
	if _, err := Entrypoints(File(".json", ".tar.gz", ".Ab9_-")); err != nil {
		t.Fatalf("refused valid extensions: %v", err)
	}
}

func TestDisplayMetadataWire(t *testing.T) {
	modes := []DisplayMode{Inline, Fullscreen}
	meta, err := DisplayMetadata(modes, Inline)
	if err != nil {
		t.Fatal(err)
	}
	modes[0] = "invalid"
	assertJSON(t, meta, `{"openai/ui":{"availableDisplayModes":["inline","fullscreen"],"preferredDisplayMode":"inline"}}`)
}

func TestDisplayMetadataValidation(t *testing.T) {
	cases := []struct {
		available []DisplayMode
		preferred DisplayMode
	}{
		{[]DisplayMode{"pip"}, ""},
		{[]DisplayMode{Inline, Inline}, ""},
		{[]DisplayMode{Inline}, Fullscreen},
		{nil, "pip"},
	}
	for _, c := range cases {
		if meta, err := DisplayMetadata(c.available, c.preferred); err == nil || meta != nil {
			t.Fatalf("accepted invalid modes: %v", c)
		}
	}
	if meta, err := DisplayMetadata(nil, ""); meta != nil || err != nil {
		t.Fatalf("empty metadata should preserve legacy defaults: %v, %v", meta, err)
	}
}

type testCaller struct{}

func callerGate(ctx context.Context) error {
	if ctx.Value(testCaller{}) != "alice" {
		return errors.New("not authorized")
	}
	return nil
}

func wire(t *testing.T, s *mcp.Server, ctx context.Context, method string, params any) map[string]any {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	resp := s.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: method, Params: b})
	if resp.Error != nil {
		t.Fatal(resp.Error)
	}
	b, err = json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func call(t *testing.T, s *mcp.Server, ctx context.Context, name string, args map[string]any) map[string]any {
	t.Helper()
	return wire(t, s, ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

func settingsFixture() SettingsConfig {
	return SettingsConfig{
		ReadTool: "settings.read", UpdateTool: "settings.update",
		Fields: map[string]Setting{
			"units": {Title: "Units", Type: "string", Enum: []string{"mm", "in"}},
			"grid":  {Title: "Show grid", Type: "boolean"},
		},
		ReadGate: callerGate, UpdateGate: callerGate,
		Read: func(context.Context) (map[string]any, error) {
			return map[string]any{"units": "mm", "grid": false}, nil
		},
		Update: func(_ context.Context, patch map[string]any) (map[string]any, error) {
			values := map[string]any{"units": "mm", "grid": false}
			for k, v := range patch {
				values[k] = v
			}
			return values, nil
		},
	}
}

func TestSettingsWire(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	discovery := wire(t, s, ctx, "server/discover", map[string]any{})
	ext := discovery["capabilities"].(map[string]any)["extensions"].(map[string]any)["openai/settings"]
	assertJSON(t, ext, `{"readTool":"settings.read","updateTool":"settings.update"}`)
	read := call(t, s, ctx, cfg.ReadTool, map[string]any{})["structuredContent"].(map[string]any)
	assertJSON(t, read["values"], `{"grid":false,"units":"mm"}`)
	if read["schema"].(map[string]any)["properties"].(map[string]any)["units"] == nil {
		t.Fatal("settings schema missing")
	}
	update := call(t, s, ctx, cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}})
	assertJSON(t, update["structuredContent"], `{"values":{"grid":true,"units":"mm"}}`)
	for _, args := range []map[string]any{
		{"set": map[string]any{}},
		{"set": map[string]any{"units": "cm"}},
		{"set": map[string]any{"unknown": true}},
		{"set": map[string]any{"grid": "yes"}},
	} {
		if got := call(t, s, ctx, cfg.UpdateTool, args); got["isError"] != true {
			t.Fatalf("invalid settings accepted: %v", args)
		}
	}
}

func TestSettingsAuthorizationAndRegistration(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.ReadGate = nil
	if RegisterSettings(s, cfg) == nil {
		t.Fatal("missing gate accepted")
	}
	cfg = settingsFixture()
	cfg.UpdateGate = nil
	if RegisterSettings(s, cfg) == nil {
		t.Fatal("missing update gate accepted")
	}
	cfg = settingsFixture()
	cfg.UpdateGate = func(context.Context) error { return errors.New("read only caller") }
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CallToolFor(context.Background(), cfg.ReadTool, map[string]any{}); err == nil {
		t.Fatal("unauthorized read")
	}
	if _, err := s.CallToolFor(context.Background(), cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}}); err == nil {
		t.Fatal("unauthorized update")
	}
	alice := context.WithValue(context.Background(), testCaller{}, "alice")
	if _, err := s.CallToolFor(alice, cfg.ReadTool, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CallToolFor(alice, cfg.UpdateTool, map[string]any{"set": map[string]any{"grid": true}}); err == nil {
		t.Fatal("read-only caller could update")
	}
	collision := settingsFixture()
	collision.ReadTool = "collision.read"
	if RegisterSettings(s, collision) == nil || s.HasTool(collision.ReadTool) || !s.HasTool(cfg.UpdateTool) {
		t.Fatal("update name collision failed rollback")
	}
	duplicate := settingsFixture()
	duplicate.ReadTool, duplicate.UpdateTool = "other.read", "other.update"
	if RegisterSettings(s, duplicate) == nil || s.HasTool(duplicate.ReadTool) || s.HasTool(duplicate.UpdateTool) {
		t.Fatal("duplicate capability left tools registered")
	}
}

func TestSettingsRejectsIncompleteValues(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.Read = func(context.Context) (map[string]any, error) { return map[string]any{"grid": false}, nil }
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), testCaller{}, "alice")
	if _, err := s.CallToolFor(ctx, cfg.ReadTool, map[string]any{}); err == nil {
		t.Fatal("missing effective setting accepted")
	}
}

func TestSettingsRefusesInvalidRegistration(t *testing.T) {
	tooMany := make(map[string]Setting, 101)
	for i := range 101 {
		tooMany[fmt.Sprintf("f%03d", i)] = Setting{Title: "Flag", Type: "boolean"}
	}
	cases := map[string]func(*SettingsConfig){
		"nil read":           func(c *SettingsConfig) { c.Read = nil },
		"nil update":         func(c *SettingsConfig) { c.Update = nil },
		"padded read tool":   func(c *SettingsConfig) { c.ReadTool = " settings.read" },
		"padded update tool": func(c *SettingsConfig) { c.UpdateTool = "settings.update " },
		"no fields":          func(c *SettingsConfig) { c.Fields = map[string]Setting{} },
		"101 fields":         func(c *SettingsConfig) { c.Fields = tooMany },
		"blank name":         func(c *SettingsConfig) { c.Fields[""] = Setting{Title: "Blank", Type: "boolean"} },
		"padded name":        func(c *SettingsConfig) { c.Fields[" pad"] = Setting{Title: "Pad", Type: "boolean"} },
		"blank title":        func(c *SettingsConfig) { c.Fields["dark"] = Setting{Title: "", Type: "boolean"} },
		"unsupported type":   func(c *SettingsConfig) { c.Fields["layout"] = Setting{Title: "Layout", Type: "object"} },
		"enum on boolean type": func(c *SettingsConfig) {
			c.Fields["dark"] = Setting{Title: "Dark", Type: "boolean", Enum: []string{"on"}}
		},
		"enum on number type": func(c *SettingsConfig) {
			c.Fields["zoom"] = Setting{Title: "Zoom", Type: "number", Enum: []string{"1"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := mcp.NewServer()
			cfg := settingsFixture()
			mutate(&cfg)
			if RegisterSettings(s, cfg) == nil {
				t.Fatalf("%s accepted", name)
			}
			if s.HasTool(cfg.ReadTool) || s.HasTool(cfg.UpdateTool) {
				t.Fatalf("%s left tools registered", name)
			}
		})
	}
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.Fields = maps.Clone(tooMany)
	delete(cfg.Fields, "f100")
	if err := RegisterSettings(s, cfg); err != nil {
		t.Fatalf("100 fields refused: %v", err)
	}
}

func TestSettingsRefusesOneToolForReadAndUpdate(t *testing.T) {
	s := mcp.NewServer()
	cfg := settingsFixture()
	cfg.UpdateTool = cfg.ReadTool
	err := RegisterSettings(s, cfg)
	if err == nil || !strings.Contains(err.Error(), "openai: invalid settings registration") {
		t.Fatalf("one tool for read and update not refused before registering: %v", err)
	}
	if s.HasTool(cfg.ReadTool) {
		t.Fatal("refused registration left the tool registered")
	}
}
