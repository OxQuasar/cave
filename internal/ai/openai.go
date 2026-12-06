package ai

import "errors"

var ErrCredentialChanged = errors.New("AI credential removed, replaced, or expired")

const openAIResponsesURL = "https://api.openai.com/v1/responses"

// Both credentials use the public Responses endpoint. Only request options
// differ: ChatGPT plan usage disallows max_output_tokens and uses a namespace.
func OpenAI(key string) HTTPProvider {
	return HTTPProvider{URL: openAIResponsesURL, Key: key, Model: "gpt-5.4-mini", Protocol: "responses", MaxTokens: 8192}
}

func OpenAIPlan(token, model string) HTTPProvider {
	return HTTPProvider{URL: openAIResponsesURL, Key: token, Model: model, Protocol: "responses", chatGPTPlan: true}
}
