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
	if slug == store.ForumSlug {
		return forumPath
	}
	return "/shared/" + url.PathEscape(slug)
}

type boardView struct {
	Page           store.Page
	Projects       []store.Project
	HiddenProjects []store.Project
	Admin          bool // Can approve proposals, edit About, propose deletion.
	Admins         []store.Profile
	Editing        bool // Approved members can edit outside the published view.
	PublishedOnly  bool
	LiveURL        string
	Path           string
	Editor         editorView
	Settings       settingsView
	Proposals      []store.Proposal
	OpenPanel      string
	AboutSaved     bool
	Deletion       *store.Deletion // The community's deletion in voting or open, if any.
	Layout         draft.Layout
}

type communityLink struct{ Title, Path, About string }

// ShowPrivateDraft drives the first render; the chat and pairing streams can
// then switch the same canvas to a newer revision without a page reload.
func (v boardView) ShowPrivateDraft() bool {
	d := v.Editor.Draft
	return v.Editing && d.HeadID != d.BaseID && d.HeadID != v.Editor.Page.LiveID
}

func (v boardView) CanvasURL() string {
	if v.ShowPrivateDraft() {
		return v.Editor.PreviewURL
	}
	return v.LiveURL
}

// communityPreview keeps the trusted page and project board around a single
// sandboxed canvas. Only the interactive board supplies a member and controls.
type communityPreview struct {
	Page                           store.Page
	Projects                       []store.Project
	CanvasURL, FrameTitle          string
	StorageDrafter, StorageBase    string
	HasCanvas, TracksDraft, IsPage bool
	PostAs                         store.User
	CanModerate, PromptToJoin      bool
	Blank                          store.Project
	Layout                         draft.Layout
}

func (v communityPreview) BackgroundURL() string { return v.Layout.BackgroundURL(v.CanvasURL) }

func (v communityPreview) Sections() []string {
	if len(v.Layout.Sections) == 0 {
		layout, _ := draft.PageLayout(nil)
		return layout.Sections
	}
	return v.Layout.Sections
}

func (v communityPreview) Path() string { return sharedPath(v.Page.Slug) }

func (v boardView) Preview(lang language, u store.User) communityPreview {
	p := communityPreview{Page: v.Page, Projects: v.Projects, CanvasURL: v.CanvasURL(),
		FrameTitle: lang.T("Community page preview", "社区页面预览"), HasCanvas: v.LiveURL != "", StorageDrafter: v.Editor.UserID, StorageBase: v.Editor.Draft.BaseID,
		TracksDraft: v.Editing, IsPage: true, CanModerate: v.Admin, PromptToJoin: !v.Editing && !v.PublishedOnly, Layout: v.Layout}
	if v.Editing || p.PromptToJoin {
		p.PostAs = u
	}
	return p
}

func (v boardView) ModeratedProjects(u store.User) communityPreview {
	return communityPreview{Page: v.Page, Projects: v.HiddenProjects, PostAs: u}
}

// reviewCommunityPreview uses a single authorized revision for canvas and layout.
// Live project data is public and read-only here.
func (a *app) reviewCommunityPreview(ctx context.Context, page store.Page, layout draft.Layout, canvasURL, frameTitle string, editing store.Draft) (*communityPreview, error) {
	projects, err := a.store.Projects(ctx, page.ID, false)
	if err != nil {
		return nil, err
	}
	return &communityPreview{Page: page, Projects: projects, CanvasURL: canvasURL, FrameTitle: frameTitle,
		HasCanvas: a.preview != "", TracksDraft: editing.UserID != "", StorageDrafter: editing.UserID, StorageBase: editing.BaseID, Layout: layout}, nil
}

func (v boardView) PublishedPath() string { return v.Path + "?view=published" }

func (v boardView) ReviewQuery() string {
	return "?" + url.Values{"from": {"board"}, "thread": {v.Editor.Active.ID}}.Encode()
}

func (a *app) home(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "home", view{Title: "Cave", User: u})
}

func (a *app) directory(w http.ResponseWriter, r *http.Request, u store.User) {
	pages, err := a.store.SharedPages(r.Context())
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	links := make([]communityLink, 0, len(pages))
	for _, p := range pages {
		if p.Slug != store.ForumSlug {
			links = append(links, communityLink{Title: p.Title, Path: sharedPath(p.Slug), About: p.About})
		}
	}
	a.render(w, r, http.StatusOK, "directory", view{Title: requestLanguage(r).T("Communities", "社区"), User: u, Data: links})
}

const newCommunityPath = "/directory/new"

type communityForm struct{ Name, About string }

func (communityForm) WeeklyLimit() int { return store.WeeklyCommunityLimit }

func (a *app) newCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "newCommunity", view{Title: "Create community", User: u, Data: communityForm{}})
}

func (a *app) createCommunity(w http.ResponseWriter, r *http.Request, u store.User) {
	lang := requestLanguage(r)
	if !readForm(w, r) || len(r.PostForm["name"]) != 1 || len(r.PostForm["about"]) != 1 {
		a.problem(w, r, http.StatusBadRequest, u, lang.T("Invalid community form.", "社区表单无效。"), newCommunityPath)
		return
	}
	form := communityForm{Name: strings.Join(strings.Fields(r.PostForm.Get("name")), " "), About: strings.TrimSpace(r.PostForm.Get("about"))}
	retry := func(status int, message string) {
		a.render(w, r, status, "newCommunity", view{Title: "Create community", User: u, Back: newCommunityPath, Message: message, Data: form})
	}
	if !validText(form.Name, 60) || strings.ContainsFunc(form.Name, unicode.IsControl) || !validText(form.About, 280) {
		retry(http.StatusBadRequest, lang.T("Enter a name of 1–60 characters and an About of 1–280 characters.", "请输入 1 至 60 个字符的名称和 1 至 280 个字符的简介。"))
		return
	}
	p, err := a.store.CreateCommunity(r.Context(), u.ID, form.Name, form.About, communityFiles(form.Name, lang))
	switch {
	case errors.Is(err, store.ErrConflict):
		retry(http.StatusBadRequest, lang.T("A community with this name already exists.", "已有同名社区。"))
	case errors.Is(err, store.ErrCommunityLimit):
		retry(http.StatusTooManyRequests, lang.T("You’ve reached this week’s community creation limit. Try again after Monday at 00:00 UTC.", "你已达到本周的社区创建上限。请在 UTC 时间周一 00:00 后重试。"))
	case err != nil:
		a.fail(w, r, u, err, newCommunityPath)
	default:
		http.Redirect(w, r, sharedPath(p.Slug), http.StatusSeeOther)
	}
}

// Community metadata is rendered by Cave, not copied into the starter canvas.
func communityFiles(name string, lang language) map[string]string {
	return map[string]string{"index.html": `<!doctype html>
<html lang="` + lang.T("en", "zh-CN") + `">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + html.EscapeString(name) + `</title></head>
<body></body>
</html>
`}
}

func (a *app) sharedPage(r *http.Request) (store.Page, error) {
	p, err := a.store.GetPageBySlug(r.Context(), r.PathValue("slug"))
	if err == nil && !p.HasProjectBoard() {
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
	v := boardView{Page: p, Path: sharedPath(p.Slug), PublishedOnly: r.URL.Query().Get("view") == "published"}
	viewerID := ""
	if !v.PublishedOnly {
		viewerID = u.ID
		v.Admin, err = a.pageAdmin(r, p, u)
		if err != nil {
			a.fail(w, r, u, err, "/")
			return
		}
		if u.Approved {
			if err := a.loadBoardEditor(r, u, &v); err != nil {
				a.fail(w, r, u, err, v.Path)
				return
			}
		}
	}
	if d, err := a.store.ActiveDeletion(r.Context(), p.ID, viewerID); err == nil {
		v.Deletion = &d
	} else if !errors.Is(err, store.ErrNotFound) {
		a.fail(w, r, u, err, "/")
		return
	}
	if v.Editing {
		v.Page = v.Editor.Page
	}
	v.LiveURL = a.publishedCanvasURL(v.Page)
	revisionID := v.Page.LiveID
	if v.ShowPrivateDraft() {
		revisionID = v.Editor.Draft.HeadID
	}
	v.Layout, err = a.store.RevisionLayout(r.Context(), p.ID, revisionID)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	projects, err := a.store.Projects(r.Context(), p.ID, v.Admin)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	for _, p := range projects {
		if p.Hidden {
			v.HiddenProjects = append(v.HiddenProjects, p)
		} else {
			v.Projects = append(v.Projects, p)
		}
	}
	a.render(w, r, http.StatusOK, "board", view{Title: p.Title, User: u, Data: v, ExternalApps: v.LiveURL != "", CommunityLayout: true})
}

// loadBoardEditor gives an approved member the page's chat and draft preview,
// and admins their Admin panel.
func (a *app) loadBoardEditor(r *http.Request, u store.User, v *boardView) error {
	ctx := r.Context()
	cursor, err := a.store.AgentCursor(ctx, v.Page.ID, u.ID)
	if err != nil {
		return err
	}
	agent, err := a.store.AgentConnection(ctx, v.Page.ID, u.ID)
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
	v.Editing = true
	v.Editor.AgentCursor = cursor
	v.Settings = settingsView{aiStatus: v.Editor.aiStatus, BoardPath: v.Path, ThreadID: v.Editor.Active.ID, Origin: a.origin, Agent: agent}
	v.Editor.AgentEventsPath = v.Settings.AgentPath() + "/events"
	v.OpenPanel = r.URL.Query().Get("panel")
	if v.Admin {
		v.Admins, err = a.store.CommunityAdmins(ctx, v.Page.ID)
		if err != nil {
			return err
		}
		v.Proposals, err = a.store.Proposals(ctx, v.Page.ID)
		v.AboutSaved = r.URL.Query().Get("about") == "saved"
	}
	return err
}

func (a *app) saveCommunityAbout(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	path := sharedPath(p.Slug)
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
	query := url.Values{"panel": {"admin"}, "about": {"saved"}}
	if thread := r.URL.Query().Get("thread"); revisionID(thread) {
		query.Set("thread", thread)
	}
	http.Redirect(w, r, path+"?"+query.Encode(), http.StatusSeeOther)
}

func (a *app) boardCredential(h func(http.ResponseWriter, *http.Request, store.User)) func(http.ResponseWriter, *http.Request, store.User) {
	return func(w http.ResponseWriter, r *http.Request, u store.User) {
		p, err := a.sharedPage(r)
		if err != nil {
			a.fail(w, r, u, err, "/")
			return
		}
		t, err := a.selectedThread(r, p.ID, u)
		if err != nil {
			a.fail(w, r, u, err, pagePath(p))
			return
		}
		query := url.Values{"panel": {"settings"}}
		if t.ID != "" {
			query.Set("thread", t.ID)
		}
		h(w, r.WithContext(context.WithValue(r.Context(), credentialReturnKey{}, pagePath(p)+"?"+query.Encode())), u)
	}
}

func validContact(contact string) bool {
	if len(contact) > 2048 || strings.ContainsAny(contact, " \\\t\r\n") {
		return false
	}
	u, err := url.Parse(contact)
	if err != nil || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https", "http":
		return u.Hostname() != ""
	case "mailto":
		return u.RawQuery == "" && !u.ForceQuery && !strings.ContainsAny(contact, "#%") && validEmail(u.Opaque)
	default:
		return false
	}
}

func validText(s string, maxRunes int) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, '\x00') && utf8.RuneCountInString(s) <= maxRunes
}

func (a *app) saveProject(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := sharedPath(p.Slug)
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid project form.", back)
		return
	}
	project := store.Project{
		ID: r.PathValue("projectID"), PageID: p.ID, AuthorID: u.ID,
		Title:       strings.TrimSpace(r.PostForm.Get("title")),
		Description: strings.TrimSpace(r.PostForm.Get("description")),
		Needs:       strings.TrimSpace(r.PostForm.Get("needs")),
		Contact:     strings.TrimSpace(r.PostForm.Get("contact")),
	}
	if !validText(project.Title, 100) || !validText(project.Description, 1000) ||
		!validText(project.Needs, 500) || !validContact(project.Contact) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a title (up to 100 characters), description (1,000), help needed (500), and an absolute HTTP(S) or email link.", back)
		return
	}
	if _, err := a.store.SaveProject(r.Context(), project); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) hideProject(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.sharedPage(r)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := sharedPath(p.Slug)
	if err := a.store.HideProject(r.Context(), p.ID, r.PathValue("projectID"), u.ID); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
