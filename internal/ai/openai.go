package ai

import "errors"

var ErrCredentialChanged = errors.New("AI credential removed, replaced, or expired")

const openAIResponsesURL = "https://api.openai.com/v1/responses"

// Both credentials use the same Responses codec and streaming loop.
func OpenAI(key string) HTTPProvider {
	return HTTPProvider{URL: openAIResponsesURL, Key: key, Model: "gpt-5.4-mini", Protocol: "responses", MaxTokens: 8192}
}

// OpenAICodex sends a Codex bearer only to the Codex Responses endpoint.
func OpenAICodex(token, account string) HTTPProvider {
	return HTTPProvider{URL: "https://chatgpt.com/backend-api/codex/responses", Key: token,
		Model: "gpt-6.2-sol", Protocol: "responses", codex: true, codexAccount: account}
}
