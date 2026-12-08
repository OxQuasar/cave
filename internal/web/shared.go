package web

import (
	"context"
	"net/http"
	"net/url"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

const (
	adminPath = "/admin"
	// sharedAccount labels the shared account as a credential kind and as its
	// usage source.
	sharedAccount credentialKind = store.SharedAISource
)

// SharedAI is Cave's own AI account, paid by the operator. Root admins choose
// which members may chat with it when they have no credential of their own.
type SharedAI struct {
	Name, Model string
	Provider    ai.Provider
}

// chatSelection resolves the provider a member's chat would use now: their own
// credential first, then the shared account if a root admin allowed them,
// then the default. The selection string goes to X-Cave-AI-Selection so a
// stale tab can't run on a provider the member no longer sees.
func (a *app) chatSelection(ctx context.Context, s sessionInfo, u store.User) (aiCredential, string, error) {
	credential, selection := a.credentials.get(s)
	if selection != defaultChatProvider || a.config.Shared == nil || !u.Approved {
		return credential, selection, nil
	}
	allowed, err := a.store.SharedAIAllowed(ctx, u.ID)
	if err != nil || !allowed {
		return credential, selection, err
	}
	return aiCredential{kind: sharedAccount}, string(sharedAccount), nil
}

// sharedRun rechecks access before every model turn, so revoking a member
// stops later turns of a run already in progress.
type sharedRun struct {
	store    *store.Store
	userID   string
	provider ai.Provider
}

func (p sharedRun) Turn(ctx context.Context, req ai.Request) (ai.Turn, error) {
	allowed, err := p.store.SharedAIAllowed(ctx, p.userID)
	if err != nil {
		return ai.Turn{}, err
	}
	if !allowed {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	return p.provider.Turn(ctx, req)
}

type adminView struct {
	Shared  *SharedAI
	Members []store.MemberUsage
	Notice  string
}

func (a *app) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET "+adminPath, a.rootRoute(a.admin))
	mux.HandleFunc("POST "+adminPath+"/shared/{userID}", a.rootRoute(a.setSharedAI))
}

func (a *app) admin(w http.ResponseWriter, r *http.Request, u store.User) {
	members, err := a.store.MemberUsage(r.Context())
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "admin", view{Title: "Root admin", User: u,
		Data: adminView{Shared: a.config.Shared, Members: members, Notice: r.URL.Query().Get("result")}})
}

func (a *app) setSharedAI(w http.ResponseWriter, r *http.Request, u store.User) {
	id := r.PathValue("userID")
	if !revisionID(id) || !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid shared account form.", adminPath)
		return
	}
	action := r.PostForm.Get("action")
	if action != "grant" && action != "revoke" {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid shared account form.", adminPath)
		return
	}
	if err := a.store.SetSharedAI(r.Context(), u.ID, id, action == "grant"); err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?"+url.Values{"result": {action + "ed"}}.Encode()+"#member-"+id, http.StatusSeeOther)
}
