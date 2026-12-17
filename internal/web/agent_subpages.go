package web

import (
	"errors"
	"net/http"

	"github.com/OxQuasar/cave/internal/store"
)

func (a *app) agentCreateSubpage(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var in struct {
		RequestID string `json:"request_id"`
		ParentID  string `json:"parent_page_id"`
		Name      string `json:"name"`
		URLSlug   string `json:"url_slug"`
	}
	if !agentInput(w, r, 4096, &in) {
		return
	}
	in.Name = communityName(in.Name)
	if !revisionID(in.RequestID) || !revisionID(in.ParentID) || !validCommunityName(in.Name) {
		http.Error(w, "Expected request_id and parent_page_id UUIDs and a subpage name of 1 to 60 characters", http.StatusBadRequest)
		return
	}
	files, err := communityFiles(in.Name, requestLanguage(r))
	if err != nil {
		a.agentError(w, err)
		return
	}
	spec := store.SubpageSpec{Name: in.Name, URLSlug: in.URLSlug}
	receipt, err := a.store.AgentCreateSubpage(r.Context(), hash, in.RequestID, in.ParentID, spec, files)
	if errors.Is(err, store.ErrInvalidSubpageURLSlug) {
		http.Error(w, "url_slug must be blank or a non-reserved name of up to 48 lowercase ASCII letters or digits separated by single hyphens", http.StatusBadRequest)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		http.Error(w, "The request ID was used with different inputs or you already have an unpublished subpage with this name under this parent.", http.StatusConflict)
		return
	}
	if err != nil {
		a.agentError(w, err)
		return
	}
	child := receipt.Page
	agentJSON(w, map[string]string{
		"request_id":     in.RequestID,
		"community_id":   child.RootID(),
		"draft_owner_id": receipt.DraftOwnerID,
		"parent_page_id": child.ParentID,
		"page_id":        child.ID,
		"page_path":      pagePath(child),
		"editor_url":     a.origin + editorPath(child.ID),
	})
}
