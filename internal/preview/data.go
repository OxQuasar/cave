package preview

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/OxQuasar/cave/internal/store"
)

//go:embed data.js
var dataClient string

const (
	dataPath         = ".cave/data/"
	defaultDataLimit = 25
	maxDataLimit     = 50
	maxDataOffset    = 10_000
)

// Only explicitly named public datasets are served. The page comes from the
// live slug or verified grant, never from a dataset argument or app session.
func (s *Server) serveData(w http.ResponseWriter, r *http.Request, page store.Page, pageID, dataset string) {
	var list func(context.Context, store.Page, int, int) (any, bool, error)
	switch dataset {
	case "members":
		list = s.listMembers
	default:
		respondError(w, r, http.StatusNotFound)
		return
	}
	limit, offset, ok := dataPagination(r.URL.RawQuery)
	if !ok {
		respondError(w, r, http.StatusBadRequest)
		return
	}
	if page.ID == "" { // Private preview: the grant gave us the ID, not current page metadata.
		var err error
		page, err = s.source.GetPage(r.Context(), pageID)
		if err != nil {
			respondSourceError(w, r, err)
			return
		}
	}
	if page.ID != pageID || page.PublicRevisionID() == "" {
		respondError(w, r, http.StatusNotFound)
		return
	}
	items, more, err := list(r.Context(), page, limit, offset)
	if err != nil {
		respondSourceError(w, r, err)
		return
	}
	var next *string
	if more && offset+limit <= maxDataOffset {
		cursor := strconv.Itoa(offset + limit)
		next = &cursor
	}
	body, err := json.Marshal(struct {
		Items      any     `json:"items"`
		NextCursor *string `json:"nextCursor"`
	}{items, next})
	if err != nil {
		respondError(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	respond(w, r, http.StatusOK, contentType(".json"), string(body))
}

func (s *Server) listMembers(ctx context.Context, page store.Page, limit, offset int) (any, bool, error) {
	if !page.HasProjectBoard() {
		return nil, false, store.ErrNotFound
	}
	members, err := s.source.CommunityMembers(ctx, page.ID, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	type member struct {
		Alias      string `json:"alias"`
		About      string `json:"about"`
		ProfileURL string `json:"profileURL"`
	}
	items := make([]member, 0, min(len(members), limit))
	for _, m := range members[:min(len(members), limit)] {
		items = append(items, member{m.DisplayAlias(), m.AboutMe, s.appOrigin + "/members/" + url.PathEscape(m.ID)})
	}
	return items, len(members) > limit, nil
}

func dataPagination(raw string) (limit, offset int, ok bool) {
	if len(raw) > 128 {
		return 0, 0, false
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return 0, 0, false
	}
	limit = defaultDataLimit
	for key, values := range query {
		if len(values) != 1 {
			return 0, 0, false
		}
		v, err := strconv.Atoi(values[0])
		if err != nil || strconv.Itoa(v) != values[0] {
			return 0, 0, false
		}
		switch {
		case key == "limit" && v >= 1 && v <= maxDataLimit:
			limit = v
		case key == "cursor" && v >= 0 && v <= maxDataOffset:
			offset = v
		default:
			return 0, 0, false
		}
	}
	return limit, offset, true
}
