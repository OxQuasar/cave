package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScreenshotPayload(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/JHsAAAAASUVORK5CYII="
	s, err := ParseScreenshot(png)
	if err != nil || s.MIME != "image/png" || s.Base64 != png {
		t.Fatal("valid screenshot not recognized", err)
	}
	if _, err := ParseScreenshot("aHR0cHM6Ly9leGFtcGxlLmNvbQ=="); err == nil {
		t.Fatal("non-image accepted")
	}
	req := Request{Messages: []Message{{Role: "user", Content: "context"}, {Role: "user", Content: "original prompt"}}, Screenshot: s, screenshotIndex: 1}
	for name, params := range map[string]map[string]any{"OpenAI": OpenAI("unused").params(req), "Anthropic": Anthropic("unused").params(req)} {
		b, err := json.Marshal(params)
		if err != nil || strings.Count(string(b), png) != 1 || !strings.Contains(string(b), "image/png") {
			t.Fatalf("%s screenshot not serialized exactly once: %v", name, err)
		}
	}
	if ScreenshotSource("codex") || ScreenshotSource("deepseek-key") || ScreenshotSource("shared") {
		t.Fatal("screenshot enabled on an unverified endpoint")
	}
}
