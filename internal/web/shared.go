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
// which members may chat with it when they have no credential of their own,
// and which of its models it uses.
type SharedAI struct {
	Name     string
	Models   []ai.Model // The first is the default.
	Provider func(ai.Model) ai.Provider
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
	Shared      *SharedAI
	SharedModel string
	Members     []store.MemberUsage
	Notice      string
}

func (a *app) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET "+adminPath, a.rootRoute(a.admin))
	mux.HandleFunc("POST "+adminPath+"/shared/{userID}", a.rootRoute(a.setSharedAI))
	mux.HandleFunc("POST "+adminPath+"/shared-model", a.rootRoute(a.setSharedModel))
}

func (a *app) admin(w http.ResponseWriter, r *http.Request, u store.User) {
	members, err := a.store.MemberUsage(r.Context())
	v := adminView{Shared: a.config.Shared, Members: members, Notice: r.URL.Query().Get("result")}
	if err == nil && v.Shared != nil {
		var m ai.Model
		m, err = a.modelFor(r.Context(), u.ID, sharedAccount)
		v.SharedModel = m.ID
	}
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "admin", view{Title: "Root admin", User: u, Data: v})
}

func (a *app) setSharedModel(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) || a.config.Shared == nil {
		a.problem(w, r, http.StatusBadRequest, u, "Choose one of the listed models.", adminPath)
		return
	}
	m, ok := ai.FindModel(a.config.Shared.Models, r.PostForm.Get("model"))
	if !ok {
		a.problem(w, r, http.StatusBadRequest, u, "Choose one of the listed models.", adminPath)
		return
	}
	if err := a.store.SetSharedModel(r.Context(), u.ID, m.ID); err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?result=model", http.StatusSeeOther)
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
