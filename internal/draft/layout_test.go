package draft

import (
	"slices"
	"testing"
)

func TestCommunityLayout(t *testing.T) {
	const image = "images/ABCDEFGHIJKLMNOPQRSTUVWXYZ.png"
	const root = "https://preview.example/p/revision/"
	files := map[string]string{"index.html": "", LayoutPath: `{"background":"` + image + `"}`}
	layout, err := PageLayout(files)
	if err != nil || !slices.Equal(layout.Sections, []string{"title", "about", "canvas", "projects"}) || layout.BackgroundURL(root+"index.html") != root+image {
		t.Fatal("bad default layout or image scope", err)
	}
	if ValidateLayoutImage(files, nil) == nil || ValidateLayoutImage(files, []string{image}) != nil {
		t.Fatal("uploaded background must be present in the revision")
	}
	for _, raw := range []string{
		`{"sections":["title","about","canvas","canvas"]}`,
		`{"sections":["title","about","canvas","posts"]}`,
		`{"background":"javascript:alert(1)"}`,
		`{"background":"https://user:secret@example.com/x"}`,
		`{"background":"../../account"}`,
		`{"surfaces":{"projects":"url(https://example.com)"}}`,
		`{"css":"body{}"}`,
	} {
		files[LayoutPath] = raw
		if Validate(files) == nil {
			t.Errorf("accepted invalid layout %s", raw)
		}
	}
}
