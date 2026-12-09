package chatrun

import (
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/store"
)

func TestModelHistoryIncludesGuidanceAndSummary(t *testing.T) {
	messages := modelHistory(store.ChatContext{Summary: "Prior decisions"}, []store.Message{{Role: "user", Content: "Earlier request"}}, "New request")
	if len(messages) != 4 || messages[0].Role != "user" ||
		!strings.HasPrefix(messages[0].Content, "Reference file: guidance.md\n\n") ||
		!strings.Contains(messages[0].Content, "cave.storage") || !strings.Contains(messages[1].Content, "Prior decisions") ||
		messages[2].Content != "Earlier request" || messages[3].Content != "New request" {
		t.Fatalf("unexpected model context: %+v", messages)
	}
}

func TestCompactionThreshold(t *testing.T) {
	history := make([]store.Message, 80)
	for i := range history {
		history[i] = store.Message{Role: "user", Content: "short"}
	}
	messages := modelHistory(store.ChatContext{}, history, "next")
	if len(messages) != 82 || shouldCompact(store.ChatContext{Input: compactAt - 1}, messages) {
		t.Fatal("small chats must keep all live messages, even past the old 40-message cap")
	}
	if !shouldCompact(store.ChatContext{Input: compactAt}, messages) {
		t.Fatal("reported context did not trigger compaction")
	}
	history = []store.Message{{Role: "user", Content: strings.Repeat("x", 4*compactAt)}}
	if !shouldCompact(store.ChatContext{}, modelHistory(store.ChatContext{}, history, "next")) {
		t.Fatal("estimated large context did not trigger compaction")
	}
}
