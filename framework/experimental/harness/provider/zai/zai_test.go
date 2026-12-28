package zai

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/providertest"
)

func TestChatRequestShape(t *testing.T) {
	url, got := providertest.CaptureChatServer(t, "Authorization", "HTTP-Referer", "X-Title")
	p := &Provider{APIKey: "sk-test", BaseURL: url}
	ch, err := p.Chat(context.Background(), &provider.Request{
		Model: "m", System: "sys",
		Messages: []provider.Message{{Role: provider.RoleUser, Content: []control.ContentBlock{{Type: "text", Text: "hello world"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	for k, want := range map[string]string{"Authorization": "Bearer sk-test", "HTTP-Referer": "", "X-Title": ""} {
		if got.Headers[k] != want {
			t.Errorf("%s = %q, want %q", k, got.Headers[k], want)
		}
	}
	providertest.AssertChatRequestBody(t, got.Body)
}

func TestChatStreamingParse(t *testing.T) {
	providertest.AssertStreamingParse(t, func(baseURL string) provider.Provider { return &Provider{APIKey: "sk-test", BaseURL: baseURL} })
}

func TestChatHTTPError401(t *testing.T) {
	providertest.AssertChatHTTPError401(t, func(baseURL string) provider.Provider { return &Provider{APIKey: "bad", BaseURL: baseURL} }, "zai")
}

func TestCatalogAndPricesAgree(t *testing.T) {
	ms, err := (&Provider{}).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range ms {
		listed[m.ID] = true
		if p, ok := provider.PricingForModel("zai", m.ID); !ok || p.InputPerMTok <= 0 || p.OutputPerMTok <= 0 || p != m.Pricing {
			t.Errorf("%s: catalog=%+v pricing=%+v ok=%v", m.ID, m.Pricing, p, ok)
		}
	}
	for _, m := range provider.ZAIModels() {
		if _, ok := provider.PricingForModel("zai", m.ID); ok && !listed[m.ID] {
			t.Errorf("%s missing from catalog", m.ID)
		}
	}
	for _, id := range []string{"glm-z1", "glm-4-plus"} {
		if _, ok := provider.PricingForModel("zai", id); ok {
			t.Errorf("%s still priced", id)
		}
	}
}

func TestSweepBaseURLAndCatalog(t *testing.T) {
	for _, tc := range []struct {
		p    Provider
		want string
	}{
		{Provider{}, defaultBase}, {Provider{CodingPlan: true}, defaultCodingBase}, {Provider{CodingPlan: true, BaseURL: "http://x"}, "http://x"},
	} {
		if got := tc.p.baseURL(); got != tc.want {
			t.Errorf("%+v baseURL = %q, want %q", tc.p, got, tc.want)
		}
	}
	if ms, _ := (&Provider{}).Models(context.Background()); len(ms) == 0 || ms[0].ID != "glm-5.1" {
		t.Errorf("first model = %+v", ms)
	}
}
