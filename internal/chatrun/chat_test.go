package chatrun

import (
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/store"
)

func TestModelHistoryKeepsOnlyConversationAndCurrentImages(t *testing.T) {
	state := store.ChatContext{Summary: "Prior decisions"}
	history := []store.Message{{Role: "user", Content: "Earlier request"}}
	messages := modelHistory(state, history, "New request", "images/upload.png")
	if len(messages) != 4 || messages[0].Role != "user" || !strings.Contains(messages[0].Content, "Prior decisions") ||
		messages[1].Content != "Earlier request" || !strings.Contains(messages[2].Content, "images/upload.png") ||
		messages[3].Content != "New request" {
		t.Fatalf("unexpected model context: %+v", messages)
	}
}

func TestCompactionThreshold(t *testing.T) {
	history := make([]store.Message, 80)
	for i := range history {
		history[i] = store.Message{Role: "user", Content: "short"}
	}
	messages := modelHistory(store.ChatContext{}, history, "next")
	if len(messages) != 81 || shouldCompact(store.ChatContext{Input: compactAt - 1}, messages) {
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
