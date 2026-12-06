package chatrun

import (
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/store"
)

func TestModelHistoryIncludesGuidanceAsReference(t *testing.T) {
	messages := modelHistory([]store.Message{{Role: "user", Content: "Earlier request"}}, "New request")
	if len(messages) != 3 || messages[0].Role != "user" ||
		!strings.HasPrefix(messages[0].Content, "Reference file: guidance.md\n\n") ||
		!strings.Contains(messages[0].Content, "CSS gradients") ||
		messages[1].Content != "Earlier request" || messages[2].Content != "New request" {
		t.Fatalf("unexpected model context: %+v", messages)
	}
}
