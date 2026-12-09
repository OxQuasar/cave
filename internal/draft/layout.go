package draft

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const LayoutPath = "page-layout.json"

var communitySections = []string{"title", "about", "canvas", "projects"}
var uploadedImagePath = regexp.MustCompile(`^images/[A-Z2-7]{26}\.(png|jpg|gif)$`)

// Layout is the editable presentation of the assembled community page. It
// contains neither executable code nor data belonging to the live widgets.
type Layout struct {
	Sections   []string          `json:"sections"`
	Background string            `json:"background,omitempty"`
	Position   string            `json:"position"`
	Spacing    string            `json:"spacing"`
	Surfaces   map[string]string `json:"surfaces,omitempty"`
}

func ValidImagePath(path string) bool { return uploadedImagePath.MatchString(path) }

func PageLayout(files map[string]string) (Layout, error) {
	layout := Layout{Sections: slices.Clone(communitySections), Position: "center", Spacing: "normal"}
	body, exists := files[LayoutPath]
	if !exists {
		return layout, nil
	}
	if len(body) > 4096 || !strings.HasPrefix(strings.TrimSpace(body), "{") {
		return Layout{}, fmt.Errorf("%s must be a JSON object under 4 KiB", LayoutPath)
	}
	d := json.NewDecoder(strings.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&layout); err != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return Layout{}, fmt.Errorf("%s contains invalid JSON or an unknown field", LayoutPath)
	}
	if len(layout.Sections) != len(communitySections) {
		return Layout{}, fmt.Errorf("sections must contain title, about, canvas, and projects exactly once")
	}
	seen := make(map[string]bool, len(communitySections))
	for _, section := range layout.Sections {
		if seen[section] || !slices.Contains(communitySections, section) {
			return Layout{}, fmt.Errorf("sections must contain title, about, canvas, and projects exactly once")
		}
		seen[section] = true
	}
	if !slices.Contains([]string{"top", "center", "bottom"}, layout.Position) {
		return Layout{}, fmt.Errorf("background position must be top, center, or bottom")
	}
	if !slices.Contains([]string{"compact", "normal", "roomy"}, layout.Spacing) {
		return Layout{}, fmt.Errorf("spacing must be compact, normal, or roomy")
	}
	for section, surface := range layout.Surfaces {
		if !seen[section] || !slices.Contains([]string{"default", "transparent", "glass", "solid"}, surface) {
			return Layout{}, fmt.Errorf("surfaces must map known sections to default, transparent, glass, or solid")
		}
	}
	if layout.Background != "" && !ValidImagePath(layout.Background) && !httpsImage(layout.Background) {
		return Layout{}, fmt.Errorf("background must be an uploaded images/ path or a direct HTTPS image URL")
	}
	return layout, nil
}

// ValidateLayoutImage ensures a local background is available in the revision.
func ValidateLayoutImage(files map[string]string, images []string) error {
	layout, err := PageLayout(files)
	if err != nil {
		return err
	}
	if ValidImagePath(layout.Background) && !slices.Contains(images, layout.Background) {
		return fmt.Errorf("%s references an image not uploaded to this revision", LayoutPath)
	}
	return nil
}

func httpsImage(raw string) bool {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\ \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.Opaque == "" && u.User == nil
}

// BackgroundURL resolves local images only under the already-authorized
// revision URL. Never use a user-supplied base or send a grant as referrer.
func (l Layout) BackgroundURL(canvasURL string) string {
	if httpsImage(l.Background) {
		return l.Background
	}
	if !ValidImagePath(l.Background) || canvasURL == "" {
		return ""
	}
	u, err := url.Parse(canvasURL)
	if err != nil || !u.IsAbs() {
		return ""
	}
	return u.ResolveReference(&url.URL{Path: l.Background}).String()
}
