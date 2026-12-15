package ai

import (
	"context"
	"encoding/json"
)

var saveDraftTool = ToolDef{"save_draft", "Checkpoint the current draft privately after the user asks to save. Call alone, after applying any edits. Does not submit or publish.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}
var submitDraftTool = ToolDef{"submit_for_review", "Prepare confirmation for the exact current community draft after the user asks to submit. Call alone, after applying any edits. Nothing is submitted unless the user confirms in Cave.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}

func isDraftAction(name string) bool {
	return name == saveDraftTool.Name || name == submitDraftTool.Name
}

// These actions operate on committed revisions, never staged files. Refuse
// mixed batches before running any tools so a failed edit can't be saved or submitted.
func draftActionResults(ctx context.Context, calls []ToolCall, opts RunOptions) ([]Message, bool) {
	found := false
	for _, call := range calls {
		found = found || isDraftAction(call.Name)
	}
	if !found {
		return nil, false
	}
	results := make([]Message, len(calls))
	for i, call := range calls {
		result := toolResult{}
		switch {
		case len(calls) != 1:
			result.Error = "Call save_draft or submit_for_review alone, after committing other changes. No actions or edits ran in this batch."
		default:
			action := opts.SaveDraft
			if call.Name == submitDraftTool.Name {
				action = opts.PrepareSubmission
			}
			if action == nil {
				result.Error = "This action is not available for this draft."
			} else if err := decodeArgs(call.Input, nil); err != nil {
				result.Error = err.Error()
			} else if err := action(ctx); err != nil {
				result.Error = err.Error()
			} else {
				result.OK = true
				text := "Saved privately. Nothing was submitted or published."
				if call.Name == submitDraftTool.Name {
					text = "Confirmation is ready in Cave chat. Tell the user to confirm there. Nothing was submitted or published."
				}
				result.Content = &text
			}
		}
		encoded, _ := json.Marshal(result)
		results[i] = Message{Role: "tool", ToolCallID: call.ID, Content: string(encoded)}
	}
	return results, true
}
