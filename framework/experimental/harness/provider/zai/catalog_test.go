package zai

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

// TestCatalogAndPricesAgree: every catalog model has a price, and every ZAI ID PricingForModel prices is in the catalog.
func TestCatalogAndPricesAgree(t *testing.T) {
	ms, err := (&Provider{}).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range ms {
		listed[m.ID] = true
		p, ok := provider.PricingForModel("zai", m.ID)
		if !ok || p.InputPerMTok <= 0 || p.OutputPerMTok <= 0 {
			t.Errorf("%s is in the catalog but PricingForModel gives %+v, %v", m.ID, p, ok)
		} else if p != m.Pricing {
			t.Errorf("%s: catalog price %+v, PricingForModel %+v", m.ID, m.Pricing, p)
		}
	}
	for _, m := range provider.ZAIModels() {
		if _, ok := provider.PricingForModel("zai", m.ID); ok && !listed[m.ID] {
			t.Errorf("%s is priced but missing from the catalog", m.ID)
		}
	}
	for _, id := range []string{"glm-z1", "glm-4-plus"} {
		if _, ok := provider.PricingForModel("zai", id); ok {
			t.Errorf("%s is priced but is no longer a ZAI model", id)
		}
	}
}
