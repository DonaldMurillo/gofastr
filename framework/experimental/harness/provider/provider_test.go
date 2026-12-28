package provider

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
)

func TestEstimateTokens(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Content: []control.ContentBlock{{Type: "text", Text: "12345678"}}},
		{Role: RoleAssistant, Content: []control.ContentBlock{{Type: "tool_use", ToolUse: &control.ToolUse{ID: "t1", Name: "grep", Input: json.RawMessage(`{"q":1}`)}}}},
		{Role: RoleUser, Content: []control.ContentBlock{{Type: "tool_result", ToolResult: &control.ToolResultBlk{ToolUseID: "t1", Content: []control.ContentBlock{{Text: "abcde"}}}}}},
	}
	if EstimateTokens(nil) != 0 || EstimateTokens(msgs) != 6 || EstimateTokens([]Message{{Content: []control.ContentBlock{{Text: "a"}}}}) != 1 {
		t.Fatal("EstimateTokens mismatch")
	}
}
func TestPricingForModel_KnownProviders(t *testing.T) {
	for _, m := range []string{"glm-5.1", "glm-4.5"} {
		if p, ok := PricingForModel("zai", m); !ok || p.InputPerMTok <= 0 || p.OutputPerMTok <= 0 {
			t.Errorf("PricingForModel(zai, %q) = %+v, %v", m, p, ok)
		}
	}
}
func TestPricingForModel_UnknownReturnsFalse(t *testing.T) {
	if _, ok := PricingForModel("nonexistent", "fake-1.0"); ok {
		t.Error("unknown provider returned ok=true")
	}
}
func TestUSDForUsage_Math(t *testing.T) {
	if usd := USDForUsage(Pricing{InputPerMTok: 2, OutputPerMTok: 8, CacheReadPerMTok: 0.2}, Usage{InputTokens: 500_000, OutputTokens: 250_000, CacheReadTokens: 100_000}); math.Abs(usd-3.02) > 0.0001 {
		t.Errorf("got %.4f, want 3.02", usd)
	}
}
func TestUSDForUsage_ZeroPricingZeroCost(t *testing.T) {
	if usd := USDForUsage(Pricing{}, Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}); usd != 0 {
		t.Errorf("got %.4f, want 0", usd)
	}
}
func TestSweepUSDPricesCacheWrites(t *testing.T) {
	if usd := USDForUsage(Pricing{CacheWritePerMTok: 3}, Usage{CacheWriteTokens: 500_000}); math.Abs(usd-1.5) > 1e-9 {
		t.Fatalf("got %v, want 1.5", usd)
	}
}
func perMTok(t *testing.T, id, s string) float64 {
	t.Helper()
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("%s: price %q: %v", id, s, err)
	}
	return v * 1e6
}
func samePrice(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }
func modelsEqual(a, b Model) bool {
	p, wp := a.Pricing, b.Pricing
	return a.Name == b.Name && a.ContextWindow == b.ContextWindow && a.MaxOutput == b.MaxOutput && a.Capabilities == b.Capabilities &&
		samePrice(p.InputPerMTok, wp.InputPerMTok) && samePrice(p.OutputPerMTok, wp.OutputPerMTok) &&
		samePrice(p.CacheReadPerMTok, wp.CacheReadPerMTok) && p.CacheWritePerMTok == wp.CacheWritePerMTok
}
func loadOpenRouterZAISnapshot(t *testing.T) map[string]Model {
	t.Helper()
	raw, err := os.ReadFile("testdata/openrouter-zai-models.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Data []struct {
			ID, Name      string
			ContextLength int `json:"context_length"`
			Architecture  struct {
				InputModalities []string `json:"input_modalities"`
			}
			Pricing struct {
				Prompt, Completion string
				InputCacheRead     string `json:"input_cache_read"`
			}
			TopProvider struct {
				MaxCompletionTokens int `json:"max_completion_tokens"`
			} `json:"top_provider"`
			SupportedParameters []string `json:"supported_parameters"`
		}
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	want := map[string]Model{}
	for _, m := range snap.Data {
		id, ok := strings.CutPrefix(m.ID, "z-ai/")
		if !ok || strings.HasSuffix(id, ":batch") || strings.HasSuffix(id, "-legal") {
			continue
		}
		want[id] = Model{
			ID: id, Name: strings.TrimPrefix(m.Name, "Z.ai: "), ContextWindow: m.ContextLength, MaxOutput: m.TopProvider.MaxCompletionTokens,
			Pricing:      Pricing{perMTok(t, id, m.Pricing.Prompt), perMTok(t, id, m.Pricing.Completion), perMTok(t, id, m.Pricing.InputCacheRead), 0},
			Capabilities: Capabilities{slices.Contains(m.Architecture.InputModalities, "image"), slices.Contains(m.SupportedParameters, "reasoning"), slices.Contains(m.SupportedParameters, "tools"), false},
		}
	}
	return want
}
func TestZAICatalogMatchesOpenRouterSnapshot(t *testing.T) {
	want := loadOpenRouterZAISnapshot(t)
	if len(want) == 0 {
		t.Fatal("snapshot holds no z-ai/ models")
	}
	got := map[string]bool{}
	for _, m := range ZAIModels() {
		got[m.ID] = true
		if w, ok := want[m.ID]; !ok {
			t.Errorf("%s not in snapshot", m.ID)
		} else if !modelsEqual(m, w) {
			t.Errorf("%s:\n table %+v\n snap  %+v", m.ID, m, w)
		}
	}
	for id := range want {
		if !got[id] {
			t.Errorf("%s missing from ZAI table", id)
		}
	}
}
