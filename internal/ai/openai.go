package ai

import "errors"

var ErrCredentialChanged = errors.New("AI credential removed, replaced, or expired")

// OpenAI uses the public OpenAI API, not a ChatGPT sign-in token. Keep the
// endpoint and model server-selected so the key cannot be sent to a user URL.
func OpenAI(key string) HTTPProvider {
	return HTTPProvider{
		URL: "https://api.openai.com/v1/chat/completions", Key: key,
		Model: "gpt-5.4-mini", Protocol: "openai", MaxTokens: 8192,
	}
}
