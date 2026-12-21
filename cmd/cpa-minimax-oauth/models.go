package main

import "encoding/json"

type modelSpec struct {
	ID      string
	Display string
	Context int64
	MaxOut  int64
}

// 账号目录不可用或尚未加载凭证时使用的兜底模型列表。
var modelSpecs = []modelSpec{
	{ID: "MiniMax-M4", Display: "M4", Context: 1000000, MaxOut: 262144},
	{ID: "DeepSeek-Flash", Display: "DeepSeek-Flash", Context: 1000000, MaxOut: 393216},
	{ID: "MiniMax-M3.1-Flash", Display: "M3.1-Flash", Context: 1000000, MaxOut: 512000},
	{ID: "MiniMax-M3", Display: "M3", Context: 1000000, MaxOut: 512000},
}

func pluginModels() []modelInfo {
	out := make([]modelInfo, 0, len(modelSpecs))
	for _, spec := range modelSpecs {
		out = append(out, spec.info())
	}
	return out
}

func (spec modelSpec) info() modelInfo {
	return modelInfo{
		ID:                         spec.ID,
		Object:                     "model",
		OwnedBy:                    providerKey,
		Type:                       providerKey,
		DisplayName:                spec.Display,
		Name:                       spec.ID,
		ContextLength:              spec.Context,
		MaxCompletionTokens:        spec.MaxOut,
		InputTokenLimit:            spec.Context,
		OutputTokenLimit:           spec.MaxOut,
		SupportedGenerationMethods: []string{"chat"},
		UserDefined:                true,
	}
}

// requestedModel 返回本次请求实际发给上游的模型名，用于校验上游未静默切换模型。
func requestedModel(payload []byte, fallback string) string {
	if len(payload) > 0 {
		var body struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(payload, &body) == nil && body.Model != "" {
			return body.Model
		}
	}
	return fallback
}
