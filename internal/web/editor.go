package web

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

const personalLinksPath = personalPath + "/links"

type settingsView struct {
	aiStatus
	Origin string
	Agent  store.AgentConnection
}

type pageLink struct{ Title, Path string }

type aiStatus struct{ AIKind, AIProfile string }

type editorView struct {
	Lang        language
	Page        store.Page
	Draft       store.Draft
	Threads     []store.Thread
	Active      store.Thread
	Messages    []store.Message
	PreviewURL  string
	PreviewSite string
	Stale       bool
	Notice      string
	Home        bool
	PagePath    string
	AISelection string
	AgentCursor int64
	ImagePaths  []string
	aiStatus
}

type proposalsView struct {
	Page      store.Page
	Proposals []store.Proposal
	PagePath  string
}

type reviewView struct {
	Page                      store.Page
	Proposal                  store.Proposal
	Diff, BaseFiles, NewFiles string
	PreviewURL, ImagePrefix   string
	AddedImages               []string
	Stale                     bool
}

func editorPath(pageID string) string   { return "/pages/" + pageID + "/editor" }
func reviewPath(pageID string) string   { return "/pages/" + pageID + "/proposals" }
func threadPath(threadID string) string { return "/threads/" + threadID }

// revisionURL is called only after authorizing the page/revision. Never allow
// an injected URL to send a signed grant to a different origin.
func (a *app) revisionURL(pageID, revisionID string) string {
	if a.config.PreviewLink == nil || a.preview == "" {
		return ""
	}
	raw := a.config.PreviewLink(pageID, revisionID)
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || strings.ContainsRune(raw, '\\') || u.Scheme+"://"+u.Host != a.preview {
		return ""
	}
	return raw
}

func (a *app) participant(r *http.Request, pageID string, u store.User) (store.Page, error) {
	p, err := a.store.GetPage(r.Context(), pageID)
	if err == nil && p.Kind != "shared" && (p.Kind != "personal" || p.OwnerID != u.ID) {
		return store.Page{}, store.ErrNotFound
	}
	return p, err
}

func (a *app) personal(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx := r.Context()
	p, err := a.store.PersonalPage(ctx, u.ID)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	cursor, err := a.store.AgentCursor(ctx, p.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	var active store.Thread
	if id := r.URL.Query().Get("thread"); id != "" {
		active, err = a.store.Thread(ctx, id, u.ID)
		if err == nil && active.PageID != p.ID {
			err = store.ErrNotFound
		}
		if err != nil {
			a.fail(w, r, u, err, personalPath)
			return
		}
	}
	data, err := a.loadEditor(r, u, p.ID, active, true)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	data.AgentCursor = cursor
	a.render(w, r, http.StatusOK, "personal", view{Title: "My page", User: u, PersonalTab: "page", Data: data})
}

func (a *app) personalLinks(w http.ResponseWriter, r *http.Request, u store.User) {
	pages, err := a.store.SharedPages(r.Context())
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	links := make([]pageLink, 0, len(pages))
	for _, page := range pages {
		links = append(links, pageLink{page.Title, sharedPath(page.Slug)})
	}
	a.render(w, r, http.StatusOK, "personalLinks", view{Title: "Links", User: u, PersonalTab: "links", Data: links})
}

func (a *app) personalSettings(w http.ResponseWriter, r *http.Request, u store.User) {
	agent, err := a.store.AgentConnection(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	credential, _ := a.openAIKeys.get(requestSession(r))
	a.render(w, r, http.StatusOK, "personalSettings", view{Title: "AI settings", User: u, PersonalTab: "settings",
		Data: settingsView{aiStatus{AIKind: credential.kind(), AIProfile: a.config.DefaultAIProfile}, a.origin, agent}})
}

func (a *app) editor(w http.ResponseWriter, r *http.Request, u store.User) {
	a.showEditor(w, r, u, r.PathValue("pageID"), store.Thread{})
}

func (a *app) thread(w http.ResponseWriter, r *http.Request, u store.User) {
	t, err := a.store.Thread(r.Context(), r.PathValue("id"), u.ID)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.showEditor(w, r, u, t.PageID, t)
}

func (a *app) showEditor(w http.ResponseWriter, r *http.Request, u store.User, pageID string, t store.Thread) {
	data, err := a.loadEditor(r, u, pageID, t, false)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "editor", view{Title: requestLanguage(r).T("Edit ", "编辑 · ") + data.Page.Title, User: u, Data: data})
}

func (a *app) loadEditor(r *http.Request, u store.User, pageID string, t store.Thread, home bool) (editorView, error) {
	ctx := r.Context()
	// GetDraft authorizes and pins live during initialization. Read the page
	// afterward so the stale check can't compare against an older live ID.
	d, err := a.store.GetDraft(ctx, pageID, u.ID)
	if errors.Is(err, store.ErrForbidden) {
		err = store.ErrNotFound
	}
	if err != nil {
		return editorView{}, err
	}
	p, err := a.participant(r, d.PageID, u)
	if err != nil {
		return editorView{}, err
	}
	if home && t.ID == "" {
		t, err = a.store.DefaultThread(ctx, p.ID, u.ID)
		if err != nil {
			return editorView{}, err
		}
	}
	threads, err := a.store.Threads(ctx, p.ID, u.ID)
	if err != nil {
		return editorView{}, err
	}
	var messages []store.Message
	if t.ID != "" {
		// Only callers that resolved this thread by owner can supply it.
		messages, err = a.store.Messages(ctx, t.ID)
		if err != nil {
			return editorView{}, err
		}
	}
	var notice string
	switch r.URL.Query().Get("notice") {
	case "submitted":
		notice = "The selected revision was submitted. The live page did not change."
	case "applied":
		notice = "Saved to your private page."
	case "restarted":
		notice = "Draft restarted from the latest live revision. Chats and submitted proposals were kept."
	case "uploaded":
		notice = "Image added to your draft. Ask AI chat where to use it."
	}
	images, err := a.store.RevisionImagePaths(ctx, p.ID, d.HeadID)
	if err != nil {
		return editorView{}, err
	}
	credential, selection := a.openAIKeys.get(requestSession(r))
	return editorView{
		Lang: requestLanguage(r), Page: p, Draft: d, Threads: threads, Active: t, Messages: messages, ImagePaths: images,
		Stale: d.BaseID != p.LiveID, Notice: notice, Home: home, PagePath: pagePath(p),
		PreviewURL: a.revisionURL(p.ID, d.HeadID), PreviewSite: a.preview,
		AISelection: selection, aiStatus: aiStatus{AIKind: credential.kind(), AIProfile: a.config.DefaultAIProfile},
	}, nil
}

func pagePath(p store.Page) string {
	if p.Kind == "shared" {
		return sharedPath(p.Slug)
	}
	return personalPath
}

func chatPath(threadID string, home bool) string {
	if home {
		return personalPath + "?" + url.Values{"thread": {threadID}}.Encode()
	}
	return threadPath(threadID)
}

func (a *app) createThread(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	t, err := a.store.NewThread(r.Context(), p.ID, u.ID)
	if err != nil {
		a.fail(w, r, u, err, editorPath(p.ID))
		return
	}
	http.Redirect(w, r, chatPath(t.ID, p.Kind == "personal" && r.URL.Query().Get("from") == "home"), http.StatusSeeOther)
}

func (v aiStatus) OwnOpenAI() bool    { return v.AIKind == openAIAPIKey }
func (v aiStatus) CodexActive() bool  { return v.AIKind == codexOAuth }
func (v aiStatus) CodexExpired() bool { return v.AIKind == codexExpired }

func (a *app) runThread(w http.ResponseWriter, r *http.Request, u store.User) {
	t, err := a.store.Thread(r.Context(), r.PathValue("id"), u.ID)
	if err == nil {
		_, err = a.participant(r, t.PageID, u)
	}
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		http.Error(w, requestLanguage(r).T("Content-Type must be application/json", "Content-Type 必须为 application/json"), http.StatusUnsupportedMediaType)
		return
	}
	if a.config.Chat == nil {
		http.Error(w, requestLanguage(r).T("Chat is unavailable", "对话功能暂不可用"), http.StatusServiceUnavailable)
		return
	}
	session := requestSession(r)
	// Recheck at provider selection, ordered with logout and credential changes.
	// A revoked session must not be mistaken for an authenticated default one.
	a.keyChanges.Lock()
	_, expiry, err := a.store.SessionUser(r.Context(), session.hash[:], time.Now().UTC())
	session.expires = expiry
	credential, selection := a.openAIKeys.get(session)
	a.keyChanges.Unlock()
	if errors.Is(err, store.ErrNotFound) || err == nil && !expiry.After(time.Now().UTC()) {
		http.Error(w, requestLanguage(r).T("Sign in again to chat", "请重新登录后再发送消息"), http.StatusUnauthorized)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	// Refuse stale tabs after a credential is added, removed, or replaced.
	// Requests without a selection can only use the default Cave provider.
	expected := r.Header.Get("X-Cave-AI-Selection")
	if expected == "" {
		expected = defaultChatProvider
	}
	if selection == defaultChatProvider && a.config.DefaultAIProfile == "off" {
		http.Error(w, requestLanguage(r).T("No AI credential is connected. Add a Codex access token or OpenAI API key in AI settings.", "尚未连接 AI 凭据。请在 AI 设置中添加 Codex 访问令牌或 OpenAI API 密钥。"), http.StatusPreconditionFailed)
		return
	}
	if expected != selection {
		http.Error(w, requestLanguage(r).T("Your AI provider changed. Reload the page and check AI settings before sending again.", "AI 提供方已发生变化。请刷新页面并检查 AI 设置后再发送。"), http.StatusPreconditionFailed)
		return
	}
	var provider ai.Provider
	if selection != defaultChatProvider {
		if credential.value == "" {
			http.Error(w, requestLanguage(r).T("Your Codex access token expired. Replace or remove it in AI settings.", "Codex 访问令牌已过期。请在 AI 设置中更换或移除令牌。"), http.StatusPreconditionFailed)
			return
		}
		provider = openAIRun{keys: &a.openAIKeys, session: session, selection: selection,
			newProvider: a.config.openAIProvider}
	}
	a.config.Chat(w, r, u, t, provider)
}

func revisionID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, ch := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if ch != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdef", ch) {
			return false
		}
	}
	return true
}

func (a *app) draftAction(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx := r.Context()
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	home := p.Kind == "personal" && r.URL.Query().Get("from") == "home"
	back := editorPath(p.ID)
	if home {
		back = personalPath
	}
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid revision form.", back)
		return
	}
	if id := r.PostForm.Get("thread_id"); id != "" {
		t, err := a.store.Thread(ctx, id, u.ID)
		if err == nil && t.PageID != p.ID {
			err = store.ErrNotFound
		}
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
		back = chatPath(t.ID, home)
	}
	// Do not fetch the latest draft or rewrite these IDs. The store atomically
	// compares the revision shown to the participant with the current draft.
	d := store.Draft{PageID: p.ID, UserID: u.ID, BaseID: r.PostForm.Get("base_id"), HeadID: r.PostForm.Get("head_id")}
	if !revisionID(d.BaseID) || !revisionID(d.HeadID) {
		a.problem(w, r, http.StatusBadRequest, u, "Select a valid base and draft revision.", back)
		return
	}
	var notice string
	switch r.PathValue("action") {
	case "submit":
		_, err = a.store.Submit(ctx, d)
		notice = "submitted"
	case "apply":
		err = a.store.ApplyPersonal(ctx, d)
		notice = "applied"
	case "restart":
		if r.PostForm.Get("confirmation") != "discard" {
			a.problem(w, r, http.StatusBadRequest, u, "Confirm that you want to discard the stale draft edits.", back)
			return
		}
		_, err = a.store.RestartDraft(ctx, p.ID, u.ID, d.HeadID)
		notice = "restarted"
	default:
		err = store.ErrNotFound
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, back+sep+"notice="+notice, http.StatusSeeOther)
}

func (a *app) proposals(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx, pageID := r.Context(), r.PathValue("pageID")
	ps, err := a.store.Proposals(ctx, pageID, u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	p, err := a.store.GetPage(ctx, pageID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "proposals", view{Title: requestLanguage(r).T("Proposals · ", "提案 · ") + p.Title, User: u, Data: proposalsView{Page: p, Proposals: ps, PagePath: pagePath(p)}})
}

func (a *app) review(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx, pageID := r.Context(), r.PathValue("pageID")
	proposal, err := a.store.ReviewProposal(ctx, pageID, r.PathValue("proposalID"), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := reviewPath(proposal.PageID)
	p, err := a.store.GetPage(ctx, proposal.PageID)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	base, err := a.store.Revision(ctx, p.ID, proposal.BaseID)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	candidate, err := a.store.Revision(ctx, p.ID, proposal.CandidateID)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	baseImages, err := a.store.RevisionImagePaths(ctx, p.ID, base.ID)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	candidateImages, err := a.store.RevisionImagePaths(ctx, p.ID, candidate.ID)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	added := slices.DeleteFunc(candidateImages, func(path string) bool { return slices.Contains(baseImages, path) })
	before, after := changedSources(base.Files, candidate.Files)
	previewURL := a.revisionURL(p.ID, candidate.ID)
	v := reviewView{
		Page: p, Proposal: proposal, Diff: draft.Diff(base.Files, candidate.Files),
		BaseFiles: before, NewFiles: after, AddedImages: added,
		PreviewURL: previewURL, ImagePrefix: strings.TrimSuffix(previewURL, "index.html"), Stale: proposal.BaseID != p.LiveID,
	}
	a.render(w, r, http.StatusOK, "review", view{Title: "Review proposal", User: u, Data: v})
}

// The compact diff can truncate long lines. Provide complete, escaped source
// for changed files so a reviewer can inspect the omitted portions.
func changedSources(base, candidate map[string]string) (string, string) {
	var paths []string
	for path, old := range base {
		if next, ok := candidate[path]; !ok || old != next {
			paths = append(paths, path)
		}
	}
	for path := range candidate {
		if _, ok := base[path]; !ok {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	show := func(files map[string]string) string {
		var text strings.Builder
		for _, path := range paths {
			text.WriteString("=== " + path + " ===\n")
			if body, ok := files[path]; ok {
				text.WriteString(body)
			} else {
				text.WriteString("[file absent]")
			}
			text.WriteString("\n\n")
		}
		return text.String()
	}
	return show(base), show(candidate)
}

func (a *app) decide(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid review form.", personalPath)
		return
	}
	decision := r.PostForm.Get("decision")
	if decision != "approve" && decision != "reject" {
		a.problem(w, r, http.StatusBadRequest, u, "Choose approve or reject.", personalPath)
		return
	}
	// Use the canonical IDs from the authorized proposal for the redirect, not
	// untrusted path segments that could contain URL delimiters.
	ctx := r.Context()
	p, err := a.store.ReviewProposal(ctx, r.PathValue("pageID"), r.PathValue("proposalID"), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back := reviewPath(p.PageID) + "/" + p.ID
	if err := a.store.Decide(ctx, p.PageID, p.ID, u.ID, decision == "approve"); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
