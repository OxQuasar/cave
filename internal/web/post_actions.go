package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

type postActionInput struct {
	store.PostCommand
	Revision     string `json:"revision,omitempty"`
	Expires      int64  `json:"expires,omitempty"`
	Confirmation string `json:"confirmation,omitempty"`
}

// Sign the exact normalized action for this page, board, and initiating
// session. The key is the session's server-side hash, never sent to a client.
func postConfirmation(session sessionInfo, pageID, key string, input postActionInput) []byte {
	input.Confirmation = ""
	payload, _ := json.Marshal(input)
	mac := hmac.New(sha256.New, session.hash[:])
	mac.Write([]byte("cave:post-confirmation:" + pageID + ":" + key + ":"))
	mac.Write(payload)
	return mac.Sum(nil)
}

func (a *app) postActionError(w http.ResponseWriter, r *http.Request, err error) {
	var fields postboard.FieldErrors
	if errors.As(err, &fields) {
		postJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "fields": fields})
		return
	}
	if errors.Is(err, store.ErrForbidden) {
		postJSON(w, http.StatusForbidden, map[string]string{"error": requestLanguage(r).T("You cannot take this action on this post.", "你无权对该帖子执行此操作。")})
		return
	}
	a.postFailure(w, r, err)
}

func (a *app) pagePostAccess(w http.ResponseWriter, r *http.Request, u store.User) {
	key := r.PathValue("board")
	raw := r.URL.Query().Get("ids")
	var ids []string
	if raw != "" {
		ids = strings.Split(raw, ",")
	}
	if len(ids) > 50 || !postboard.ValidName(key) {
		a.postActionError(w, r, store.ErrInvalidPost)
		return
	}
	for _, id := range ids {
		if !revisionID(id) {
			a.postActionError(w, r, store.ErrInvalidPost)
			return
		}
	}
	p, err := a.postingPage(r)
	if err != nil {
		a.postActionError(w, r, err)
		return
	}
	viewer := ""
	if u.Approved {
		viewer = u.ID
	}
	access := store.PostAccess{CanPublish: viewer != "", Items: map[string]store.PostPermissions{}}
	if draft := r.URL.Query().Get("draft"); draft != "" {
		if !revisionID(draft) || viewer == "" {
			a.postActionError(w, r, store.ErrForbidden)
			return
		}
		_, err = a.store.DraftPostBoard(r.Context(), p, key, draft, viewer)
		// Draft controls are for simulation, not a claim about live privileges.
		for _, id := range ids {
			access.Items[id] = store.PostPermissions{Edit: true, Delete: true, Hide: true}
		}
	} else {
		access, err = a.store.PostAccess(r.Context(), p, key, viewer, ids)
	}
	if err != nil {
		a.postActionError(w, r, err)
		return
	}
	postJSON(w, http.StatusOK, struct {
		store.PostAccess
		Entry string `json:"entry,omitempty"`
		Draft bool   `json:"draft"`
	}{access, postEntry(u), r.URL.Query().Get("draft") != ""})
}

func postEntry(u store.User) string {
	if u.Approved {
		return ""
	}
	if u.ID != "" {
		return "/enter"
	}
	return "/login"
}

func (a *app) pagePostAction(w http.ResponseWriter, r *http.Request, u store.User) {
	key, phase := r.PathValue("board"), r.PathValue("phase")
	if !postboard.ValidName(key) || (phase != "prepare" && phase != "commit" && phase != "simulate") {
		http.NotFound(w, r)
		return
	}
	var in postActionInput
	if !agentInput(w, r, 48<<10, &in) {
		return
	}
	if !in.Valid() || (in.ID != "" && !revisionID(in.ID)) || (in.Revision != "" && !revisionID(in.Revision)) {
		a.postActionError(w, r, store.ErrInvalidPost)
		return
	}
	p, err := a.postingPage(r)
	if err != nil {
		a.postActionError(w, r, err)
		return
	}
	if phase == "commit" {
		confirmation, err := base64.RawURLEncoding.DecodeString(in.Confirmation)
		if err != nil || in.Expires <= time.Now().UTC().Unix() || !hmac.Equal(confirmation, postConfirmation(requestSession(r), p.ID, key, in)) {
			postJSON(w, http.StatusForbidden, map[string]string{"error": requestLanguage(r).T("This confirmation expired or your sign-in changed. Try again.", "确认已过期或登录状态已更改，请重试。")})
			return
		}
		var id string
		err = a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
			var err error
			id, err = a.store.RunPostCommand(r.Context(), p.ID, key, u.ID, in.Revision, in.PostCommand)
			return err
		})
		if err != nil {
			a.postActionError(w, r, err)
			return
		}
		postJSON(w, http.StatusOK, map[string]string{"status": "done", "id": id})
		return
	}
	if phase == "simulate" {
		draft, err := a.store.DraftPostBoard(r.Context(), p, key, in.Revision, u.ID)
		if err == nil && (in.Action == "publish" || in.Action == "edit") {
			in.Content, err = draft.Normalize(key, in.Content)
		}
		if err != nil {
			a.postActionError(w, r, err)
			return
		}
		postJSON(w, http.StatusOK, struct {
			Status string `json:"status"`
			store.PostCommand
		}{"simulated", in.PostCommand})
		return
	}
	if in.Revision != "" && in.Revision != p.PublicRevisionID() {
		a.postActionError(w, r, store.ErrConflict)
		return
	}
	board, command, target, err := a.store.PreparePostCommand(r.Context(), p, key, u.ID, in.PostCommand)
	if err != nil {
		a.postActionError(w, r, err)
		return
	}
	lang := requestLanguage(r)
	label := board.Label
	if key == postboard.Projects {
		label = lang.T("Project board", "项目板")
	} else if key == postboard.Forum {
		label = lang.T("Forum discussions", "论坛讨论")
	}
	page := p.Title
	if p.Kind == "personal" {
		profile, err := a.store.PublicProfile(r.Context(), p.OwnerID)
		if err != nil {
			a.postActionError(w, r, err)
			return
		}
		page = profile.DisplayAlias()
	}
	// Return the signed canonical command and target only to the trusted shell.
	payload := postActionInput{PostCommand: command, Revision: p.PublicRevisionID(), Expires: time.Now().UTC().Add(5 * time.Minute).Unix()}
	payload.Confirmation = base64.RawURLEncoding.EncodeToString(postConfirmation(requestSession(r), p.ID, key, payload))
	postJSON(w, http.StatusOK, map[string]any{"page": page, "board": label, "target": target, "payload": payload, "fields": board.Fields})
}
