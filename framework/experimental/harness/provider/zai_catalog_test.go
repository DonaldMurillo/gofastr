package provider

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type openRouterModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"context_length"`
	Architecture  struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	Pricing struct {
		Prompt         string `json:"prompt"`
		Completion     string `json:"completion"`
		InputCacheRead string `json:"input_cache_read"`
	} `json:"pricing"`
	TopProvider struct {
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	SupportedParameters []string `json:"supported_parameters"`
}

func perMTok(t *testing.T, id, usdPerToken string) float64 {
	t.Helper()
	if usdPerToken == "" {
		return 0
	}
	v, err := strconv.ParseFloat(usdPerToken, 64)
	if err != nil {
		t.Fatalf("%s: price %q: %v", id, usdPerToken, err)
	}
	return v * 1e6
}

func samePrice(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }

// TestZAICatalogMatchesOpenRouterSnapshot: every ZAI row equals its z-ai/ row in testdata, and every z-ai/ row but the OpenRouter-only variants has a ZAI row.
func TestZAICatalogMatchesOpenRouterSnapshot(t *testing.T) {
	raw, err := os.ReadFile("testdata/openrouter-zai-models.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct{ Data []openRouterModel }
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
			ID:            id,
			Name:          strings.TrimPrefix(m.Name, "Z.ai: "),
			ContextWindow: m.ContextLength,
			MaxOutput:     m.TopProvider.MaxCompletionTokens,
			Pricing: Pricing{
				InputPerMTok:     perMTok(t, id, m.Pricing.Prompt),
				OutputPerMTok:    perMTok(t, id, m.Pricing.Completion),
				CacheReadPerMTok: perMTok(t, id, m.Pricing.InputCacheRead),
			},
			Capabilities: Capabilities{
				ToolUse:  slices.Contains(m.SupportedParameters, "tools"),
				Thinking: slices.Contains(m.SupportedParameters, "reasoning"),
				Vision:   slices.Contains(m.Architecture.InputModalities, "image"),
			},
		}
	}
	if len(want) == 0 {
		t.Fatal("snapshot holds no z-ai/ models")
	}
	got := map[string]bool{}
	for _, m := range ZAIModels() {
		got[m.ID] = true
		w, ok := want[m.ID]
		if !ok {
			t.Errorf("%s is in the ZAI table but not in the OpenRouter snapshot", m.ID)
			continue
		}
		p, wp := m.Pricing, w.Pricing
		if m.Name != w.Name || m.ContextWindow != w.ContextWindow || m.MaxOutput != w.MaxOutput || m.Capabilities != w.Capabilities ||
			!samePrice(p.InputPerMTok, wp.InputPerMTok) || !samePrice(p.OutputPerMTok, wp.OutputPerMTok) ||
			!samePrice(p.CacheReadPerMTok, wp.CacheReadPerMTok) || p.CacheWritePerMTok != wp.CacheWritePerMTok {
			t.Errorf("%s:\n table    %+v\n snapshot %+v", m.ID, m, w)
		}
	}
	for id := range want {
		if !got[id] {
			t.Errorf("%s is in the OpenRouter snapshot but not in the ZAI table", id)
		}
	}
}
