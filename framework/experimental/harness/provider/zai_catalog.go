package provider

// ZAIModels returns a copy of the ZAI model catalog with each model's prices; PricingForModel("zai", id) reads the same table.
func ZAIModels() []Model { return append([]Model(nil), zaiModels...) }

var zaiModels = []Model{
	zaiModel("glm-5.1", "GLM 5.1", 204_800, 131_072, toolsThinking, 1.4, 4.4, 0.26),
	zaiModel("glm-5.3-prime", "GLM 5.3 Prime", 1_000_000, 131_072, toolsThinking, 1.68, 5.28, 0.336),
	zaiModel("glm-5.3-flashx", "GLM 5.3 FlashX", 1_048_576, 131_072, toolsThinkingVision, 0.37, 1.25, 0.075),
	zaiModel("glm-5.3-flash", "GLM 5.3 Flash", 1_048_576, 131_072, toolsThinkingVision, 0.0356, 0.0815, 0.03),
	zaiModel("glm-5.3", "GLM 5.3", 1_048_576, 943_718, toolsThinking, 0.0699, 1.4, 0.0689),
	zaiModel("glm-5.2", "GLM 5.2", 1_048_576, 943_718, toolsThinking, 0.007, 5.8, 0.006),
	zaiModel("glm-5v-turbo", "GLM 5V Turbo", 202_752, 131_072, toolsThinkingVision, 1.2, 4, 0.24),
	zaiModel("glm-5-turbo", "GLM 5 Turbo", 202_752, 131_072, toolsThinking, 1.2, 4, 0.24),
	zaiModel("glm-5", "GLM 5", 204_800, 131_072, toolsThinking, 1, 3.2, 0.2),
	zaiModel("glm-4.7-flash", "GLM 4.7 Flash", 131_072, 117_964, toolsThinking, 0.0605, 0.4, 0),
	zaiModel("glm-4.7", "GLM 4.7", 204_800, 131_072, toolsThinking, 0.4, 1.75, 0.08),
	zaiModel("glm-4.6v", "GLM 4.6V", 131_072, 32_768, toolsThinkingVision, 0.3, 0.9, 0.05),
	zaiModel("glm-4.6", "GLM 4.6", 202_752, 131_072, toolsThinking, 0.5, 2, 0.1),
	zaiModel("glm-4.5v", "GLM 4.5V", 65_536, 16_384, toolsThinkingVision, 0.6, 1.8, 0.11),
	zaiModel("glm-4.5", "GLM 4.5", 131_072, 98_304, toolsThinking, 0.6, 2.2, 0.11),
	zaiModel("glm-4.5-air", "GLM 4.5 Air", 131_072, 98_304, toolsThinking, 0.2, 1.1, 0.03),
}

var (
	toolsThinking       = Capabilities{ToolUse: true, Thinking: true}
	toolsThinkingVision = Capabilities{ToolUse: true, Thinking: true, Vision: true}
)

func zaiModel(id, name string, context, maxOut int, caps Capabilities, in, out, cacheRead float64) Model {
	return Model{
		ID:            id,
		Name:          name,
		ContextWindow: context,
		MaxOutput:     maxOut,
		Pricing:       Pricing{InputPerMTok: in, OutputPerMTok: out, CacheReadPerMTok: cacheRead},
		Capabilities:  caps,
	}
}
