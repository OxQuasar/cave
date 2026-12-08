package ai

// Model is a selectable model and the reasoning effort Cave sends with it.
// Effort values follow each provider's docs; "" leaves the model default.
type Model struct {
	ID, Effort string
}

// Each list starts with its default. The OpenAI API rejects effort "none" on
// Sol and Astra, so they reason at "low", like every Codex model.
var (
	OpenAIModels = []Model{
		{"gpt-5.4-mini", "none"}, {"gpt-6-luna", "none"}, {"gpt-6.1-terra", "none"},
		{"gpt-6.2-sol", "low"}, {"gpt-6.2-astra", "low"},
	}
	CodexModels = []Model{
		{"gpt-6.2-sol", "low"}, {"gpt-6-luna", "low"}, {"gpt-6.1-terra", "low"}, {"gpt-6.2-astra", "low"},
	}
	AnthropicModels = []Model{
		{"claude-sonnet-5-5", "medium"}, {"claude-haiku-5-5", "medium"}, {"claude-opus-5-5", "medium"}, {"claude-fable-5-2", "medium"},
	}
	DeepSeekModels = []Model{{ID: "deepseek-flash"}, {ID: "deepseek-v4-pro"}}
)

// FindModel returns the listed model with id, or the list's default.
func FindModel(models []Model, id string) (Model, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	if len(models) == 0 {
		return Model{}, false
	}
	return models[0], false
}

// With returns the provider set to use m.
func (p OpenAIProvider) With(m Model) OpenAIProvider {
	p.Model, p.Effort = m.ID, m.Effort
	return p
}

// With returns the provider set to use m.
func (p AnthropicProvider) With(m Model) AnthropicProvider {
	p.Model, p.Effort = m.ID, m.Effort
	return p
}
