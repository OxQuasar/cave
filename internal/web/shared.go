package web

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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

// chatSelection resolves the provider a member's chat would use now: session
// credential, remembered credential, shared account if granted, then the default.
// X-Cave-AI-Selection prevents a stale tab from switching providers silently.
func (a *app) chatSelection(ctx context.Context, s sessionInfo, u store.User) (aiCredential, string, error) {
	c, selection, err := a.ownChatSelection(ctx, s, u)
	if err != nil || selection != defaultChatProvider {
		return c, selection, err
	}
	if a.config.Shared == nil || !u.Approved {
		return c, selection, nil
	}
	allowance, err := a.store.SharedAllowance(ctx, u.ID)
	if err != nil || !allowance.Allowed {
		return c, selection, err
	}
	return aiCredential{kind: sharedAccount}, string(sharedAccount), nil
}

// sharedRun rechecks access and the weekly cap before every model turn, so
// revoking a member or reaching the cap stops later turns of a run already in
// progress. A single call can still take a member past the cap.
type sharedRun struct {
	store    *store.Store
	userID   string
	session  sessionInfo
	provider ai.Provider
}

func (p sharedRun) Turn(ctx context.Context, req ai.Request) (ai.Turn, error) {
	u, _, err := p.store.SessionUser(ctx, p.session.hash[:], time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) || (err == nil && (!u.Approved || u.ID != p.userID)) {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	if err != nil {
		return ai.Turn{}, err
	}
	allowance, err := p.store.SharedAllowance(ctx, p.userID)
	if err != nil {
		return ai.Turn{}, err
	}
	if !allowance.Allowed {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	if allowance.Exhausted() {
		return ai.Turn{}, store.ErrCapReached
	}
	return p.provider.Turn(ctx, req)
}

// parseTokens reads a token count such as "250000", "500K" or "2.5M".
// Empty means no cap (0).
func parseTokens(s string) (int64, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" {
		return 0, true
	}
	scale := 1.0
	switch {
	case strings.HasSuffix(s, "K"):
		scale, s = 1e3, strings.TrimSuffix(s, "K")
	case strings.HasSuffix(s, "M"):
		scale, s = 1e6, strings.TrimSuffix(s, "M")
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || n < 0 || n*scale > 1e15 || math.IsNaN(n) {
		return 0, false
	}
	return int64(math.Round(n * scale)), true
}

type adminView struct {
	Shared      *SharedAI
	SharedModel string
	DefaultCap  int64
	AutoGrant   bool
	Members     []store.MemberUsage
	RootAdmins  []store.RootAdmin
	OnlineCount int
	Notice      string
}

func (a *app) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET "+adminPath, a.rootRoute(a.admin))
	mux.HandleFunc("POST "+adminPath+"/shared/{userID}", a.rootRoute(a.setSharedAI))
	mux.HandleFunc("POST "+adminPath+"/shared-model", a.rootRoute(a.setSharedModel))
	mux.HandleFunc("POST "+adminPath+"/shared-cap", a.rootRoute(a.setSharedDefaultCap))
	mux.HandleFunc("POST "+adminPath+"/shared-auto-grant", a.rootRoute(a.setSharedAutoGrant))
	mux.HandleFunc("POST "+adminPath+"/members/{userID}", a.rootRoute(a.setMemberSuspension))
}

func (a *app) admin(w http.ResponseWriter, r *http.Request, u store.User) {
	members, err := a.store.MemberUsage(r.Context())
	v := adminView{Shared: a.config.Shared, Members: members, Notice: r.URL.Query().Get("result")}
	if err == nil {
		v.RootAdmins, err = a.store.RootAdmins(r.Context())
	}
	if err == nil {
		v.OnlineCount, err = a.store.OnlineMembers(r.Context(), time.Now().UTC())
	}
	if err == nil {
		v.DefaultCap, err = a.store.SharedDefaultCap(r.Context())
	}
	if err == nil {
		v.AutoGrant, err = a.store.SharedAutoGrant(r.Context())
	}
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
	var err error
	switch action := r.PostForm.Get("action"); action {
	case "grant", "revoke":
		err = a.store.SetSharedAI(r.Context(), u.ID, id, action == "grant")
	case "cap":
		cap, ok := parseTokens(r.PostForm.Get("cap"))
		if !ok {
			a.problem(w, r, http.StatusBadRequest, u, "Enter a token count such as 500000, 500K or 2.5M, or leave it empty.", adminPath)
			return
		}
		err = a.store.SetSharedCap(r.Context(), u.ID, id, cap)
	default:
		a.problem(w, r, http.StatusBadRequest, u, "Invalid shared account form.", adminPath)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?"+url.Values{"result": {r.PostForm.Get("action")}}.Encode()+"#member-"+id, http.StatusSeeOther)
}

func (a *app) setSharedDefaultCap(w http.ResponseWriter, r *http.Request, u store.User) {
	var cap int64
	ok := readForm(w, r)
	if ok {
		cap, ok = parseTokens(r.PostForm.Get("cap"))
	}
	if !ok {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a token count such as 500000, 500K or 2.5M, or leave it empty.", adminPath)
		return
	}
	if err := a.store.SetSharedDefaultCap(r.Context(), u.ID, cap); err != nil {
		a.fail(w, r, u, err, adminPath)
		return
	}
	http.Redirect(w, r, adminPath+"?result=default-cap", http.StatusSeeOther)
}
