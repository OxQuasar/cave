package chatrun

import (
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/store"
)

func TestModelHistoryIncludesGuidanceAsReference(t *testing.T) {
	messages, omitted := modelHistory([]store.Message{{Role: "user", Content: "Earlier request"}}, "New request")
	if len(messages) != 3 || omitted != 0 || messages[0].Role != "user" ||
		!strings.HasPrefix(messages[0].Content, "Reference file: guidance.md\n\n") ||
		!strings.Contains(messages[0].Content, "CSS gradients") ||
		messages[1].Content != "Earlier request" || messages[2].Content != "New request" {
		t.Fatalf("unexpected model context: %+v", messages)
	}
}

func TestModelHistoryCountsOmittedMessages(t *testing.T) {
	var history []store.Message
	for range 30 {
		history = append(history, store.Message{Role: "user", Content: "ask"}, store.Message{Role: "assistant", Content: "reply"})
	}
	messages, omitted := modelHistory(history, "next")
	// 40 newest messages, then the guidance reference and the prompt.
	if omitted != 20 || len(messages) != 42 || messages[1].Role != "user" {
		t.Fatalf("omitted %d, kept %d messages", omitted, len(messages))
	}
	big := []store.Message{{Role: "user", Content: strings.Repeat("x", 70<<10)}, {Role: "assistant", Content: "ok"}, {Role: "user", Content: "small"}}
	if messages, omitted := modelHistory(big, "next"); omitted != 2 || len(messages) != 3 {
		t.Fatalf("byte limit: omitted %d, kept %d", omitted, len(messages))
	}
}
