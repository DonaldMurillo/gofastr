package provider

// PricingForModel returns the static per-million-token rates for a provider's model, and false when the pair is unknown.
func PricingForModel(providerName, modelID string) (Pricing, bool) {
	if providerName == "zai" {
		for _, m := range zaiModels {
			if m.ID == modelID {
				return m.Pricing, true
			}
		}
	}
	return Pricing{}, false
}

// USDForUsage returns the USD cost of u at p; a zero Pricing costs nothing.
func USDForUsage(p Pricing, u Usage) float64 {
	return (float64(u.InputTokens)*p.InputPerMTok + float64(u.OutputTokens)*p.OutputPerMTok +
		float64(u.CacheReadTokens)*p.CacheReadPerMTok + float64(u.CacheWriteTokens)*p.CacheWritePerMTok) / 1_000_000
}
