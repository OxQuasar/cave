package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

const personalPath = "/personal"

func sharedPath(slug string) string {
	return "/shared/" + url.PathEscape(slug)
}

type boardView struct {
	Page                store.Page
	Admin               bool // Inherits review and subpage creation authority from the root.
	Admins              []store.Profile
	Ancestors, Children []communityLink
	PublicLinks         *publicCommunityLinks
	Editing             bool // An approved member is previewing their draft.
	PublishedOnly       bool // Honor old links to the visitor view without admin controls.
	LiveURL             string
	Path                string
	Editor              editorView
	OwnUnpublished      []store.UnpublishedChild
	Settings            settingsView
	Proposals           []store.Proposal
	OpenPanel           string
	NameSaved           bool
	AboutSaved          bool
	MembershipSaved     bool
	Deletion            *store.Deletion // The community's deletion in voting or open, if any.
}

type communityLink struct{ Title, Path, About, LegacyPaths string }

func (v boardView) Frame(lang language) pageFrame {
	if v.Editing {
		return v.Editor.Frame()
	}
	return newPageFrame(v.Page, v.LiveURL, lang.T("Community page", "社区页面")).withActions(v.Page)
}

func (v boardView) DraftPath() string     { return draftPath(v.Page, "") }
func (v boardView) CommunityPath() string { return sharedPath(v.Page.RootURLSlug()) }

func (v boardView) ReviewQuery() string {
	q := url.Values{"from": {"board"}}
	if v.Editing {
		q.Set("view", "draft")
	}
	if v.Editor.Active.ID != "" {
		q.Set("thread", v.Editor.Active.ID)
	}
	return "?" + q.Encode()
}

func (a *app) home(w http.ResponseWriter, r *http.Request, u store.User) {
	if u.Approved {
		http.Redirect(w, r, personalPath, http.StatusSeeOther)
		return
	}
	a.render(w, r, http.StatusOK, "home", view{Title: "Cave", User: u})
}

func (a *app) directory(w http.ResponseWriter, r *http.Request, u store.User) {
	pages, err := a.store.SharedPages(r.Context())
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.render(w, r, http.StatusOK, "directory", view{Title: requestLanguage(r).T("Communities", "社区"), User: u, Data: communityLinks(pages)})
}

const newCommunityPath = "/directory/new"

type communityForm struct{ Name, About string }

func (communityForm) WeeklyLimit() int { return store.WeeklyCommunityLimit }

func communityName(s string) string { return strings.Join(strings.Fields(s), " ") }

func validCommunityName(s string) bool {
	return validText(s, 60) && !strings.ContainsFunc(s, unicode.IsControl)
}

func (a *app) newCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "newCommunity", view{Title: "Create community", User: u, Data: communityForm{}})
}

func (a *app) createCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["name"]) != 1 || len(r.PostForm["about"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid community form.", "社区表单无效。"), newCommunityPath)
		return
	}
	form := communityForm{Name: communityName(r.PostForm.Get("name")), About: strings.TrimSpace(r.PostForm.Get("about"))}
	retry := func(status int, message string) {
		a.render(w, r, status, "newCommunity", view{Title: "Create community", User: u, Back: newCommunityPath, Message: message, Data: form})
	}
	if !validCommunityName(form.Name) || !validText(form.About, 280) {
		retry(http.StatusBadRequest, lang.T("Enter a name of 1–60 characters and an About of 1–280 characters.", "请输入 1 至 60 个字符的名称和 1 至 280 个字符的简介。"))
		return
	}
	files, err := communityFiles(form.Name, lang)
	if err != nil {
		a.fail(w, r, u, err, newCommunityPath)
		return
	}
	p, err := a.store.CreateCommunity(r.Context(), u.ID, form.Name, form.About, files)
	switch {
	case errors.Is(err, store.ErrConflict):
		retry(http.StatusBadRequest, lang.T("A community with this name already exists.", "已有同名社区。"))
	case errors.Is(err, store.ErrCommunityLimit):
		retry(http.StatusTooManyRequests, lang.T("You’ve reached this week’s community creation limit. Try again after Monday at 00:00 UTC.", "你已达到本周的社区创建上限。请在 UTC 时间周一 00:00 后重试。"))
	case err != nil:
		a.fail(w, r, u, err, newCommunityPath)
	default:
		http.Redirect(w, r, pagePath(p), http.StatusSeeOther)
	}
}

func communityFiles(name string, lang language) (map[string]string, error) {
	files := map[string]string{"index.html": `<!doctype html>
<html lang="` + lang.T("en", "zh-CN") + `">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + html.EscapeString(name) + `</title></head>
<body></body>
</html>
`}
	return files, draft.StarterCommunity(files)
}

func (a *app) sharedPage(r *http.Request) (store.Page, error) {
	slug := r.PathValue("slug")
	if key := r.PathValue("subpage"); key != "" {
		return a.store.CommunitySubpage(r.Context(), slug, key)
	}
	return a.store.CommunityRoot(r.Context(), slug)
}

func (a *app) sharedParticipant(r *http.Request, u store.User) (store.Page, error) {
	p, err := a.sharedPage(r)
	if err == nil && (!u.Approved || !p.MayEdit(u.ID)) {
		return store.Page{}, store.ErrNotFound
	}
	return p, err
}

func (a *app) publishedCanvasURL(p store.Page) string {
	id := p.PublicRevisionID()
	if a.preview == "" || id == "" {
		return ""
	}
	return a.preview + "/live/" + url.PathEscape(p.Slug) + "/" + id + "/"
}

func (a *app) board(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	if p.IsUnpublished() {
		if !u.Approved || !p.MayEdit(u.ID) || r.URL.Query().Get("view") == "published" {
			a.fail(w, r, u, store.ErrNotFound, "/")
			return
		}
		if !draftView(r) {
			q := r.URL.Query()
			q.Set("view", "draft")
			http.Redirect(w, r, pagePath(p)+"?"+q.Encode(), http.StatusSeeOther)
			return
		}
	}
	path := pagePath(p)
	if !p.IsUnpublished() && r.URL.EscapedPath() != path {
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, path, http.StatusPermanentRedirect)
		return
	}
	v := boardView{Page: p, Path: path, OpenPanel: r.URL.Query().Get("panel"), PublishedOnly: r.URL.Query().Get("view") == "published"}
	if err := a.loadSubpageNavigation(r.Context(), &v); err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	viewerID := ""
	if !v.PublishedOnly {
		viewerID = u.ID
		v.Admin, err = a.pageAdmin(r, p, u)
		if err != nil {
			a.fail(w, r, u, err, "/")
			return
		}
		if u.Approved && draftView(r) {
			if err := a.loadBoardEditor(r, u, &v); err != nil {
				a.fail(w, r, u, err, v.Path)
				return
			}
		}
		if v.Admin {
			if !p.IsSubpage() {
				v.Admins, err = a.store.CommunityAdmins(r.Context(), p.ID)
			}
			if err == nil {
				v.Proposals, err = a.store.Proposals(r.Context(), p.ID)
			}
			if err != nil {
				a.fail(w, r, u, err, v.Path)
				return
			}
			v.NameSaved = r.URL.Query().Get("name") == "saved"
			v.AboutSaved = r.URL.Query().Get("about") == "saved"
			v.MembershipSaved = r.URL.Query().Get("membership") == "saved"
		}
	}
	if d, err := a.store.ActiveDeletion(r.Context(), p.RootID(), viewerID); err == nil {
		v.Deletion = &d
	} else if !errors.Is(err, store.ErrNotFound) {
		a.fail(w, r, u, err, "/")
		return
	}
	if v.Editing {
		v.Page = v.Editor.Page
	}
	v.LiveURL = a.publishedCanvasURL(v.Page)
	a.render(w, r, http.StatusOK, "board", view{Title: p.Title, User: u, Data: v, ExternalApps: v.LiveURL != "" || v.Editor.PreviewSite != ""})
}

// loadBoardEditor gives an approved member the shared page's private draft,
// chat, and AI settings.
func (a *app) loadBoardEditor(r *http.Request, u store.User, v *boardView) error {
	ctx := r.Context()
	cursor, err := a.store.AgentCursor(ctx, v.Page.ID, u.ID)
	if err != nil {
		return err
	}
	agents, err := a.store.AgentConnections(ctx, v.Page.ID, u.ID)
	if err != nil {
		return err
	}
	t, err := a.selectedThread(r, v.Page.ID, u)
	if err != nil {
		return err
	}
	v.Editor, err = a.loadEditor(r, u, v.Page.ID, t, boardEditor)
	if err != nil {
		return err
	}
	p := v.Editor.Page
	if !p.IsUnpublished() {
		v.OwnUnpublished, err = a.store.OwnUnpublishedChildren(ctx, p.ID, u.ID)
		if err != nil {
			return err
		}
	}
	v.Editing = true
	v.Editor.AgentCursor = cursor
	v.Settings = settingsView{
		aiStatus: v.Editor.aiStatus, BoardPath: v.Path, ThreadID: v.Editor.Active.ID, Origin: a.origin, Agents: agents,
		CanGrantApproval: v.Admin && !p.IsUnpublished(), CanGrantCommunityApproval: v.Admin,
		PageID: p.ID, CommunityID: p.RootID(), DraftOwnerID: u.ID,
	}
	if p.IsSubpage() {
		v.Settings.CommunitySettingsPath = v.CommunityPath() + "?view=draft&panel=settings"
	}
	v.Editor.AgentEventsPath = v.Settings.AgentPath() + "/events"
	v.OpenPanel = r.URL.Query().Get("panel")
	return nil
}

func (a *app) saveCommunityName(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := pagePath(p)
	query := communityAdminQuery(r)
	back := path + "?" + query.Encode()
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["name"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid community name form.", "社区名称表单无效。"), back)
		return
	}
	name := communityName(r.PostForm.Get("name"))
	if !validCommunityName(name) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Enter a community name of 1–60 characters.", "请输入 1 至 60 个字符的社区名称。"), back)
		return
	}
	switch err := a.store.SetSharedName(r.Context(), p.ID, u.ID, name); {
	case errors.Is(err, store.ErrConflict):
		a.problem(w, r, http.StatusConflict, u, lang.T("A community with this name already exists.", "已有同名社区。"), back)
	case err != nil:
		a.fail(w, r, u, err, back)
	default:
		query.Set("name", "saved")
		http.Redirect(w, r, path+"?"+query.Encode(), http.StatusSeeOther)
	}
}

func (a *app) saveCommunityAbout(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := pagePath(p)
	back := path + "?panel=admin"
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["about"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid About form.", "简介表单无效。"), back)
		return
	}
	about := strings.TrimSpace(r.PostForm.Get("about"))
	if !validText(about, 280) {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Enter a description of 1–280 characters.", "请输入 1 至 280 个字符的简介。"), back)
		return
	}
	if err := a.store.SetSharedAbout(r.Context(), p.ID, u.ID, about); err != nil {
		a.fail(w, r, u, err, path)
		return
	}
	query := communityAdminQuery(r)
	query.Set("about", "saved")
	http.Redirect(w, r, path+"?"+query.Encode(), http.StatusSeeOther)
}

func communityAdminQuery(r *http.Request) url.Values {
	query := url.Values{"panel": {"admin"}}
	if r.URL.Query().Get("view") == "draft" {
		query.Set("view", "draft")
	}
	if thread := r.URL.Query().Get("thread"); revisionID(thread) {
		query.Set("thread", thread)
	}
	return query
}

func (a *app) boardCredential(h func(http.ResponseWriter, *http.Request, store.User)) func(http.ResponseWriter, *http.Request, store.User) {
	return func(w http.ResponseWriter, r *http.Request, u store.User) {
		p, err := a.sharedParticipant(r, u)
		if err != nil {
			a.fail(w, r, u, err, "/")
			return
		}
		t, err := a.selectedThread(r, p.ID, u)
		if err != nil {
			a.fail(w, r, u, err, pagePath(p))
			return
		}
		query := url.Values{"panel": {"settings"}, "view": {"draft"}}
		if t.ID != "" {
			query.Set("thread", t.ID)
		}
		h(w, r.WithContext(context.WithValue(r.Context(), credentialReturnKey{}, pagePath(p)+"?"+query.Encode())), u)
	}
}

func validText(s string, maxRunes int) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, '\x00') && utf8.RuneCountInString(s) <= maxRunes
}
