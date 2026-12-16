package web

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

func agentJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func agentInput(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		http.Error(w, "Invalid JSON request", http.StatusBadRequest)
		return false
	}
	return true
}

type agentTargetInput struct {
	PageID json.RawMessage `json:"page_id"`
}

func (in agentTargetInput) target(w http.ResponseWriter) (store.AgentTarget, bool) {
	var id string
	if in.PageID != nil && (json.Unmarshal(in.PageID, &id) != nil || !revisionID(id)) {
		http.Error(w, "Expected a page_id UUID", http.StatusBadRequest)
		return store.AgentTarget{}, false
	}
	return store.AgentTarget{PageID: id}, true
}

func (a *app) agentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrAgentTargetRequired):
		http.Error(w, "page_id is required for a community pairing", http.StatusBadRequest)
	case errors.Is(err, store.ErrAgentTargetForbidden):
		http.Error(w, "This page is not available to this pairing.", http.StatusForbidden)
	case errors.Is(err, store.ErrForbidden), errors.Is(err, store.ErrNotFound):
		http.Error(w, "Connection expired, already used or revoked. Pair again in the page’s AI settings.", http.StatusUnauthorized)
	case errors.Is(err, store.ErrAgentApproval):
		http.Error(w, "This pairing cannot approve that proposal.", http.StatusForbidden)
	case errors.Is(err, store.ErrAgentSubmission):
		http.Error(w, "This pairing cannot submit proposals directly. Use the signed-in confirmation in Cave.", http.StatusForbidden)
	case errors.Is(err, store.ErrProposalChanged):
		http.Error(w, "The proposal changed. Review its current candidate before approving.", http.StatusConflict)
	case errors.Is(err, store.ErrFirstPublicationConflict):
		http.Error(w, "First-publication precondition not met. Check the page and its proposals before proceeding.", http.StatusConflict)
	case errors.Is(err, store.ErrConflict):
		http.Error(w, "Version conflict. Check the page’s draft for newer edits or restart it if the live page changed.", http.StatusConflict)
	default:
		a.config.Log.Error("local agent operation failed", "type", fmt.Sprintf("%T", err))
		http.Error(w, "Agent service unavailable", http.StatusServiceUnavailable)
	}
}

func (a *app) agentTarget(r *http.Request, u store.User) (store.Page, error) {
	if r.PathValue("slug") != "" {
		return a.sharedParticipant(r, u)
	}
	return a.store.PersonalPage(r.Context(), u.ID)
}

func (a *app) pairAgent(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.agentTarget(r, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	const permission = "allow_submit_and_publish"
	const owner = "draft_owner_id"
	if !readForm(w, r) {
		http.Error(w, "Invalid pairing form. Reload AI settings and try again.", http.StatusBadRequest)
		return
	}
	form := r.PostForm
	communityScope := form.Has("scope")
	allowPublish := form.Get(permission) == "yes"
	invalidPermission := form.Has(permission) && (len(form[permission]) != 1 || !allowPublish)
	if communityScope {
		if !p.IsCommunity() || len(form["scope"]) != 1 || form.Get("scope") != "community" || invalidPermission {
			http.Error(w, "Invalid community pairing options. Reload AI settings and try again.", http.StatusBadRequest)
			return
		}
		for key := range form {
			if key != "scope" && key != permission && key != owner {
				http.Error(w, "Invalid community pairing options. Reload AI settings and try again.", http.StatusBadRequest)
				return
			}
		}
	} else if form.Has("allow_approve") || form.Has("allow_create_subpage") || invalidPermission {
		http.Error(w, "Invalid pairing permissions. Reload AI settings and try again.", http.StatusBadRequest)
		return
	}
	// Bind publishing consent to the account displayed in settings. Keep old
	// draft-only and exact-page requests valid when they omit the owner.
	if form.Has(owner) || (communityScope && allowPublish) {
		if len(form[owner]) != 1 || !revisionID(form.Get(owner)) {
			http.Error(w, "Expected one draft owner. Reload AI settings and try again.", http.StatusBadRequest)
			return
		}
		if form.Get(owner) != u.ID {
			http.Error(w, "The signed-in account has changed. Reload AI settings and try again.", http.StatusConflict)
			return
		}
	}
	code, hash, err := newAgentCredential(communityScope)
	var id string
	if err == nil {
		err = a.withActiveSession(r.Context(), requestSession(r), u.ID, func() error {
			var err error
			if communityScope {
				id, err = a.store.PairCommunityAgent(r.Context(), p.RootID(), u.ID, hash, allowPublish)
			} else {
				id, err = a.store.PairAgent(r.Context(), p.ID, u.ID, hash, allowPublish)
			}
			return err
		})
	}
	if err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, map[string]string{"code": code, "connection_id": id})
}

func (a *app) disconnectAgent(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.agentTarget(r, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	back := aiSettings
	if p.Kind == "shared" {
		back = draftPath(p, "") + "&panel=settings"
	}
	id := r.PathValue("connectionID")
	if id != "" && !revisionID(id) {
		a.fail(w, r, u, store.ErrNotFound, back)
		return
	}
	if err := a.store.DisconnectAgent(r.Context(), p.ID, u.ID, id); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// An older app must not interpret a community grant anchored at the root
// as a legacy page grant. Neither the prefixed credential nor its stripped
// suffix can match the legacy parser and digest together.
const communityAgentPrefix = "community."

func agentCredentialHash(value string) []byte {
	secret, community := strings.CutPrefix(value, communityAgentPrefix)
	hash := tokenHash(secret)
	if !community || hash == nil {
		return hash
	}
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

func newAgentCredential(community bool) (string, []byte, error) {
	value, hash, err := newToken()
	if err == nil && community {
		value = communityAgentPrefix + value
		hash = agentCredentialHash(value)
	}
	return value, hash, err
}

func (a *app) exchangeAgent(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code string }
	if !agentInput(w, r, 1024, &in) {
		return
	}
	pair := agentCredentialHash(in.Code)
	if pair == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	token, hash, err := newAgentCredential(strings.HasPrefix(in.Code, communityAgentPrefix))
	if err == nil {
		err = a.store.ExchangeAgent(r.Context(), pair, hash)
	}
	if err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, map[string]string{"token": token})
}

func agentToken(r *http.Request) []byte {
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil
	}
	return agentCredentialHash(value)
}

func (a *app) agentStatus(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var target store.AgentTarget
	if ids, ok := r.URL.Query()["page_id"]; ok {
		if len(ids) != 1 || !revisionID(ids[0]) {
			http.Error(w, "Expected a page_id UUID", http.StatusBadRequest)
			return
		}
		target.PageID = ids[0]
	}
	scope, err := a.store.AgentScope(r.Context(), hash, target)
	if err != nil {
		a.agentError(w, err)
		return
	}
	var expiresAt *string
	if scope.ExpiresAt != nil {
		value := scope.ExpiresAt.UTC().Format(time.RFC3339Nano)
		expiresAt = &value
	}
	status := map[string]any{
		"page_path":      pagePath(scope.Page),
		"page_id":        scope.Page.ID,
		"draft_owner_id": scope.OwnerID,
		"expires_at":     expiresAt,
	}
	if scope.CommunityScope {
		status["scope"] = "community"
		status["community_id"] = scope.Page.RootID()
		status["parent_page_id"] = nil
		if scope.Page.ParentID != "" {
			status["parent_page_id"] = scope.Page.ParentID
		}
		status["can_create_subpages"] = scope.CanCreateSubpages
	}
	if scope.CanApprove {
		status["can_approve_own_proposals"] = true
	}
	if scope.CanSubmit {
		status["can_submit_proposals"] = true
		if scope.Page.IsUnpublished() {
			status["can_submit_first_publication"] = true
		}
	}
	agentJSON(w, status)
}

func (a *app) agentMessage(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var in struct {
		agentTargetInput
		Turn   string `json:"turn_id"`
		Prompt string `json:"prompt"`
	}
	if !agentInput(w, r, 64<<10, &in) {
		return
	}
	if !revisionID(in.Turn) || strings.TrimSpace(in.Prompt) == "" || strings.ContainsRune(in.Prompt, 0) || utf8.RuneCountInString(in.Prompt) > 4000 {
		http.Error(w, "Expected a turn UUID and a message of 1 to 4000 characters", http.StatusBadRequest)
		return
	}
	target, ok := in.target(w)
	if !ok {
		return
	}
	snapshot, err := a.store.AgentMessage(r.Context(), hash, target, in.Turn, in.Prompt)
	if err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, snapshot)
}

func (a *app) rebaseAgentTurn(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	var in struct {
		agentTargetInput
		Turn string `json:"turn_id"`
	}
	if !agentInput(w, r, 1024, &in) {
		return
	}
	if !revisionID(in.Turn) {
		http.Error(w, "Expected a turn UUID", http.StatusBadRequest)
		return
	}
	target, ok := in.target(w)
	if !ok {
		return
	}
	snapshot, err := a.store.RebaseAgentTurn(r.Context(), hash, target, in.Turn)
	if err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, snapshot)
}

func (a *app) finishAgentTurn(w http.ResponseWriter, r *http.Request) {
	hash := agentToken(r)
	if hash == nil {
		a.agentError(w, store.ErrForbidden)
		return
	}
	if err := a.store.CheckAgent(r.Context(), hash); err != nil {
		a.agentError(w, err)
		return
	}
	var in struct {
		agentTargetInput
		Turn string `json:"turn_id"`
		store.AgentSnapshot
		Failed bool `json:"failed"`
	}
	// JSON escaping can expand each source byte to six wire bytes.
	if !agentInput(w, r, 8*draft.MaxBytes, &in) {
		return
	}
	if !revisionID(in.Turn) || !revisionID(in.RevisionID) {
		http.Error(w, "Expected a turn and revision UUID", http.StatusBadRequest)
		return
	}
	target, ok := in.target(w)
	if !ok {
		return
	}
	if in.Failed {
		if err := a.store.FailAgentTurn(r.Context(), hash, target, in.Turn, in.RevisionID); err != nil {
			a.agentError(w, err)
			return
		}
		agentJSON(w, map[string]string{"status": "failed"})
		return
	}
	if err := draft.Validate(in.Files); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, err := a.store.FinishAgentTurn(r.Context(), hash, target, in.Turn, in.RevisionID, in.Files)
	if err != nil {
		a.agentError(w, err)
		return
	}
	agentJSON(w, map[string]string{"revision_id": id})
}

func (a *app) watchAgent(w http.ResponseWriter, r *http.Request, u store.User) {
	after := r.Header.Get("Last-Event-ID")
	if after == "" {
		after = r.URL.Query().Get("after")
	}
	cursor, err := strconv.ParseInt(after, 10, 64)
	if err != nil || cursor < 0 {
		http.Error(w, "Invalid event cursor", http.StatusBadRequest)
		return
	}
	p, err := a.agentTarget(r, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	// Reconnect below the listener's write deadline; EventSource sends its cursor.
	expiry := time.NewTimer(time.Minute)
	defer expiry.Stop()
	first := true
	for {
		events, err := a.store.AgentEvents(r.Context(), p.ID, u.ID, cursor)
		if err != nil {
			return
		}
		if first || len(events) > 0 {
			// A logout in another tab must end delivery on the open stream.
			_, current, err := a.authenticate(r)
			if err != nil || current.ID != u.ID || !current.Approved {
				return
			}
			d, err := a.store.GetDraft(r.Context(), p.ID, u.ID)
			if err != nil {
				return
			}
			var publishedID string
			if p.Kind == "shared" {
				current, err := a.store.GetPage(r.Context(), p.ID)
				if err != nil || current.Kind != "shared" {
					return
				}
				publishedID = current.LiveID
			}
			send := func(kind string, id int64) error {
				payload, err := json.Marshal(map[string]any{"kind": kind, "base_id": d.BaseID, "revision_id": d.HeadID,
					"url": a.revisionURL(p.ID, d.HeadID), "can_undo": d.CanUndoAI,
					"published_id": publishedID, "saved_id": d.SavedID})
				if err == nil {
					_, err = fmt.Fprintf(w, "id: %d\nevent: agent\ndata: %s\n\n", id, payload)
				}
				return err
			}
			if first && len(events) == 0 && send("sync", cursor) != nil {
				return
			}
			for _, e := range events {
				kind := e.Kind
				if e.Changed {
					kind = "draft_updated"
				}
				if send(kind, e.ID) != nil {
					return
				}
				cursor = e.ID
			}
			if controller.Flush() != nil {
				return
			}
			first = false
		}
		select {
		case <-r.Context().Done():
			return
		case <-expiry.C:
			return
		case <-poll.C:
		}
	}
}
