package ai

import "encoding/json"

var inspectPageTool = ToolDef{"inspect_page", "Inspect the page's public metadata and live datasets. For its editable layout and behavior, read index.html and its styles and scripts. This tool does not render the page.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}

type PageContext struct {
	Title        string   `json:"title"`
	About        string   `json:"about"`
	Datasets     []string `json:"datasets"`
	Projects     []string `json:"public_project_titles,omitempty"`
	MoreProjects bool     `json:"more_projects,omitempty"`
}

func inspectPage(page *PageContext) (toolResult, error) {
	return toolResult{OK: true, Page: page}, nil
}
