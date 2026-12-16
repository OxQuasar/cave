package web

import (
	"bytes"
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/store"
)

type settingsView struct {
	aiStatus
	Origin                            string
	Agents                            []store.AgentConnection
	CanGrantApproval                  bool
	CanGrantCommunityApproval         bool
	BoardPath, ThreadID               string
	PageID, CommunityID, DraftOwnerID string
	CommunitySettingsPath             string
}

func (v settingsView) AgentPath() string {
	if v.BoardPath != "" {
		return v.BoardPath + "/agent"
	}
	return personalPath + "/agent"
}

func (v settingsView) CredentialAction(suffix string) string {
	if v.BoardPath == "" {
		return personalPath + suffix
	}
	path := v.BoardPath + suffix
	if v.ThreadID != "" {
		path += "?" + url.Values{"thread": {v.ThreadID}}.Encode()
	}
	return path
}

type editorSurface string

const (
	homeEditor  editorSurface = "home"
	boardEditor editorSurface = "board"
)

type aiStatus struct {
	AIKind, AIProfile, SharedName string
	Model                         string     // The model chat uses with this credential.
	ModelOptions                  []ai.Model // Models the member may switch between; none for the shared account.
	SharedUsed, SharedCap         int64      // Shared tokens this week and the cap (0 = none).
	CanRemember, UsingRemembered  bool
	RememberedKind                credentialKind // Also set when a session credential takes priority.
	RememberedVersion             string
}

func (v aiStatus) RememberedIs(kind string) bool { return string(v.RememberedKind) == kind }

func (v aiStatus) RememberedLabel(lang language) string {
	switch v.RememberedKind {
	case openAIKey:
		return lang.T("OpenAI API key", "OpenAI API 密钥")
	case anthropicKey:
		return lang.T("Anthropic API key", "Anthropic API 密钥")
	case deepSeekKey:
		return lang.T("DeepSeek API key", "DeepSeek API 密钥")
	case codexToken:
		return lang.T("Codex access token", "Codex 访问令牌")
	}
	return ""
}

// SharedCapReached reports a used-up weekly shared-account cap.
func (v aiStatus) SharedCapReached() bool { return v.SharedCap > 0 && v.SharedUsed >= v.SharedCap }

func (a *app) aiStatus(ctx context.Context, u store.User, c aiCredential, selection string) (aiStatus, error) {
	s := aiStatus{AIKind: c.status(), AIProfile: a.config.DefaultAIProfile,
		CanRemember: a.config.RememberedKeys != nil, UsingRemembered: c.remembered}
	if c.remembered {
		s.RememberedKind = c.kind
		s.RememberedVersion = strings.TrimPrefix(selection, rememberedSelectionPrefix)
	} else if c.kind != "" && c.kind != sharedAccount {
		info, err := a.store.RememberedCredential(ctx, u.ID)
		if err != nil {
			return s, err
		}
		s.RememberedKind, s.RememberedVersion = credentialKind(info.Kind), info.Version
	}
	if a.config.Shared != nil {
		s.SharedName = a.config.Shared.Name
	}
	if c.kind == "" || s.CodexExpired() {
		return s, nil
	}
	m, err := a.modelFor(ctx, u.ID, c.kind)
	s.Model = m.ID
	if c.kind != sharedAccount {
		s.ModelOptions = a.modelsFor(c.kind)
	} else if err == nil {
		var allowance store.SharedAllowance
		allowance, err = a.store.SharedAllowance(ctx, u.ID)
		s.SharedUsed, s.SharedCap = allowance.Used, allowance.Cap
	}
	return s, err
}

type editorView struct {
	Lang             language
	Page             store.Page
	Draft            store.Draft
	Threads          []store.Thread
	Active           store.Thread
	Messages         []store.Message
	PreviewURL       string
	PreviewSite      string
	Stale            bool
	Notice           string
	Surface          editorSurface
	PagePath         string
	UserID           string
	AISelection      string
	AgentCursor      int64
	AgentEventsPath  string
	ImagePaths       []string
	WebSearchEnabled bool
	Usage            store.ThreadUsage // Of the active chat.
	aiStatus
}

type personalView struct {
	editorView
	Previewing bool
	Public     memberProfileView
}

func draftView(r *http.Request) bool {
	q := r.URL.Query()
	return q.Get("view") == "draft" || (q.Get("view") == "" && q.Get("panel") == "" && revisionID(q.Get("thread")))
}

func draftPath(p store.Page, threadID string) string {
	q := url.Values{"view": {"draft"}}
	if threadID != "" {
		q.Set("thread", threadID)
	}
	return pagePath(p) + "?" + q.Encode()
}

type proposalsView struct {
	Page            store.Page
	Proposals       []store.Proposal
	PendingChildren []store.UnpublishedChild
	PagePath        string
	ReviewQuery     string
	Admin           bool // The viewer can approve or reject.
}

type reviewView struct {
	Page                      store.Page
	Proposal                  store.Proposal
	Discussion                proposalDiscussionView
	Diff, BaseFiles, NewFiles string
	PreviewURL, ImagePrefix   string
	ReviewURL, BackURL        string
	PagePath                  string
	AddedImages               []string
	Stale, Admin              bool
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
	if err == nil && (!u.Approved || !p.MayEdit(u.ID)) {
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
	v := personalView{Previewing: draftView(r)}
	if v.Previewing {
		active, err := a.selectedThread(r, p.ID, u)
		if err != nil {
			a.fail(w, r, u, err, personalPath)
			return
		}
		cursor, err := a.store.AgentCursor(ctx, p.ID, u.ID)
		if err == nil {
			v.editorView, err = a.loadEditor(r, u, p.ID, active, homeEditor)
		}
		if err != nil {
			a.fail(w, r, u, err, personalPath)
			return
		}
		v.AgentCursor = cursor
		v.AgentEventsPath = personalPath + "/agent/events"
	} else {
		switch r.URL.Query().Get("notice") {
		case "published":
			v.Notice = "Saved privately and published to your public homepage."
		}
		profile := store.Profile{ID: u.ID, Alias: u.Alias, AboutMe: u.AboutMe}
		v.Public, err = a.publicHome(ctx, p, profile, requestLanguage(r))
		if err != nil {
			a.fail(w, r, u, err, personalPath)
			return
		}
	}
	a.render(w, r, http.StatusOK, "personal", view{Title: "My Home", User: u, PersonalTab: "page", Data: v,
		ExternalApps: v.PreviewSite != "" || v.Public.Frame.URL != ""})
}

func (a *app) personalSettings(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.store.PersonalPage(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	agents, err := a.store.AgentConnections(r.Context(), p.ID, u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	credential, selection, err := a.chatSelection(r.Context(), requestSession(r), u)
	var status aiStatus
	if err == nil {
		status, err = a.aiStatus(r.Context(), u, credential, selection)
	}
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	a.render(w, r, http.StatusOK, "personalSettings", view{Title: "AI settings", User: u, PersonalTab: "settings",
		Data: settingsView{aiStatus: status, Origin: a.origin, Agents: agents}})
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
	p, err := a.participant(r, pageID, u)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	http.Redirect(w, r, draftPath(p, t.ID), http.StatusSeeOther)
}

func (a *app) selectedThread(r *http.Request, pageID string, u store.User) (store.Thread, error) {
	return a.pageThread(r, pageID, u, r.URL.Query().Get("thread"))
}

func (a *app) pageThread(r *http.Request, pageID string, u store.User, id string) (store.Thread, error) {
	if id == "" {
		return store.Thread{}, nil
	}
	t, err := a.store.Thread(r.Context(), id, u.ID)
	if err == nil && t.PageID != pageID {
		return store.Thread{}, store.ErrNotFound
	}
	return t, err
}

func (a *app) pageAdmin(r *http.Request, p store.Page, u store.User) (bool, error) {
	if p.Kind != "shared" || !u.Approved {
		return false, nil
	}
	return a.store.IsAdmin(r.Context(), p.ID, u.ID)
}

func (a *app) loadEditor(r *http.Request, u store.User, pageID string, t store.Thread, surface editorSurface) (editorView, error) {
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
	if surface == boardEditor && p.Kind != "shared" {
		return editorView{}, store.ErrNotFound
	}
	if t.ID == "" {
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
	var usage store.ThreadUsage
	if t.ID != "" {
		// Only callers that resolved this thread by owner can supply it.
		messages, err = a.store.Messages(ctx, t.ID)
		if err == nil {
			usage, err = a.store.ThreadUsage(ctx, t.ID)
		}
		if err != nil {
			return editorView{}, err
		}
	}
	var notice string
	switch r.URL.Query().Get("notice") {
	case "submitted":
		notice = "The selected revision was submitted. The live page did not change."
		if p.IsUnpublished() {
			notice = requestLanguage(r).T("Submitted to community admins. The subpage is still unpublished.", "已提交给社区管理员。此子页面尚未发布。")
		}
	case "applied":
		notice = "Saved privately. Your public homepage did not change."
		if p.IsUnpublished() {
			notice = requestLanguage(r).T("Saved privately. The subpage remains unpublished and any proposal is unchanged.", "已私下保存。子页面仍未发布，提案未变更。")
		} else if p.Kind == "shared" {
			notice = "Saved privately. The published page and any proposal are unchanged."
		}
	case "restarted":
		notice = "Draft restarted from the latest live revision. Chats and submitted proposals were kept."
	case "rebased":
		notice = "Draft rebased onto the latest live version. Nothing was published."
	case "uploaded":
		notice = "Image added to your draft. Ask AI chat where to use it."
	case "undone":
		notice = "Last AI edit undone. The live page did not change."
	case "cancelled-to-save":
		notice = "Draft restored to your last private save."
	case "cancelled-to-public":
		notice = "Draft restored to the published version. Your private save is unchanged."
		if p.IsUnpublished() {
			notice = requestLanguage(r).T("Draft restored to the subpage’s starting version. Your private save is unchanged.", "草稿已恢复到子页面的初始版本。上次私下保存的版本未变更。")
		}
	}
	images, err := a.store.RevisionImagePaths(ctx, p.ID, d.HeadID)
	if err != nil {
		return editorView{}, err
	}
	credential, selection, err := a.chatSelection(ctx, requestSession(r), u)
	if err != nil {
		return editorView{}, err
	}
	status, err := a.aiStatus(ctx, u, credential, selection)
	if err != nil {
		return editorView{}, err
	}
	return editorView{
		Lang: requestLanguage(r), Page: p, Draft: d, Threads: threads, Active: t, Messages: messages, ImagePaths: images,
		Stale: d.BaseID != p.LiveID, Notice: notice, Surface: surface, PagePath: pagePath(p),
		PreviewURL: a.revisionURL(p.ID, d.HeadID), PreviewSite: a.preview, Usage: usage,
		UserID: u.ID, AISelection: selection, WebSearchEnabled: a.config.WebSearchEnabled, aiStatus: status,
	}, nil
}

func pagePath(p store.Page) string {
	if p.IsSubpage() {
		return sharedPath(p.RootURLSlug()) + "/p/" + url.PathEscape(p.URLSlug())
	}
	if p.IsCommunity() {
		return sharedPath(p.URLSlug())
	}
	return personalPath
}

// NeedsCredential reports that chat has no provider: no credential of the
// member's own, no shared grant, and no Cave default.
func (v editorView) NeedsCredential() bool {
	return !v.HasCredential() && !v.CodexExpired() && v.AIProfile == "off"
}

func (v editorView) Home() bool  { return v.Surface == homeEditor }
func (v editorView) Board() bool { return v.Surface == boardEditor }

func (v editorView) CanSaveDraft() bool {
	return v.Draft.HeadID != v.Draft.BaseID && v.Draft.HeadID != v.Draft.SavedID && (!v.Stale || v.Page.Kind == "shared")
}

func (v editorView) CanCancelDraft() bool {
	if v.Page.Kind == "shared" {
		return v.Draft.HeadID != v.Page.LiveID
	}
	return !v.Stale && v.Draft.HeadID != v.Page.PublishedID && (v.Page.PublishedID != "" || v.Draft.HeadID != v.Draft.BaseID)
}

func (v editorView) SurfaceQuery() string { return "?from=" + string(v.Surface) }

func (v editorView) ThreadPath(id string) string {
	return draftPath(v.Page, id)
}

func (v editorView) ThreadPanelPath(id string) string {
	query := url.Values{"from": {string(v.Surface)}}
	if id != "" {
		query.Set("thread", id)
	}
	return "/pages/" + v.Page.ID + "/threads?" + query.Encode()
}

func (v editorView) DeleteQuery() string {
	query := url.Values{"from": {string(v.Surface)}}
	if v.Active.ID != "" {
		query.Set("thread", v.Active.ID)
	}
	return "?" + query.Encode()
}

func chatTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") }

func (v editorView) RunPath() string {
	if v.Board() {
		return pagePath(v.Page) + threadPath(v.Active.ID) + "/run"
	}
	return threadPath(v.Active.ID) + "/run"
}

func pageEditor(p store.Page) editorSurface {
	if p.Kind == "personal" {
		return homeEditor
	}
	return boardEditor
}

func (a *app) chatPanel(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	t, err := a.selectedThread(r, p.ID, u)
	if err != nil {
		a.fail(w, r, u, err, pagePath(p))
		return
	}
	a.renderChatPanel(w, r, u, p, t)
}

func (a *app) renderChatPanel(w http.ResponseWriter, r *http.Request, u store.User, p store.Page, t store.Thread) {
	back := draftPath(p, "")
	data, err := a.loadEditor(r, u, p.ID, t, pageEditor(p))
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "chatPanel", data); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func wantsChatPanel(r *http.Request) bool { return r.Header.Get("X-Cave-Chat-Panel") == "1" }

func (a *app) createThread(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	t, err := a.store.NewThread(r.Context(), p.ID, u.ID)
	if err != nil {
		a.fail(w, r, u, err, draftPath(p, ""))
		return
	}
	if wantsChatPanel(r) {
		a.renderChatPanel(w, r, u, p, t)
		return
	}
	http.Redirect(w, r, draftPath(p, t.ID), http.StatusSeeOther)
}

func (a *app) deleteThread(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.participant(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	active, err := a.selectedThread(r, p.ID, u)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.fail(w, r, u, err, pagePath(p))
		return
	}
	id := r.PathValue("id")
	if err := a.store.DeleteThread(r.Context(), p.ID, id, u.ID); err != nil {
		a.fail(w, r, u, err, draftPath(p, active.ID))
		return
	}
	if active.ID == id || active.ID == "" {
		threads, err := a.store.Threads(r.Context(), p.ID, u.ID)
		if err != nil {
			a.fail(w, r, u, err, pagePath(p))
			return
		}
		active = store.Thread{}
		if len(threads) > 0 {
			active = threads[0]
		}
	}
	if wantsChatPanel(r) {
		a.renderChatPanel(w, r, u, p, active)
		return
	}
	http.Redirect(w, r, draftPath(p, active.ID), http.StatusSeeOther)
}

func (v aiStatus) OwnOpenAI() bool           { return v.AIKind == string(openAIKey) }
func (v aiStatus) OwnAnthropic() bool        { return v.AIKind == string(anthropicKey) }
func (v aiStatus) OwnDeepSeek() bool         { return v.AIKind == string(deepSeekKey) }
func (v aiStatus) CodexActive() bool         { return v.AIKind == string(codexToken) }
func (v aiStatus) CodexExpired() bool        { return v.AIKind == codexExpired }
func (v aiStatus) SharedActive() bool        { return v.AIKind == string(sharedAccount) }
func (v aiStatus) CanAttachScreenshot() bool { return ai.ScreenshotSource(v.AIKind) }

// HasCredential reports a usable credential of the member's own or a grant
// to the shared account.
func (v aiStatus) HasCredential() bool {
	return v.OwnOpenAI() || v.OwnAnthropic() || v.OwnDeepSeek() || v.CodexActive() || v.SharedActive()
}

func (a *app) replayThread(w http.ResponseWriter, r *http.Request, u store.User) {
	if !u.Approved || u.ID == "" {
		http.Error(w, "Sign in to Cave first.", http.StatusUnauthorized)
		return
	}
	if a.config.ChatReplay == nil || !revisionID(r.PathValue("runID")) {
		http.NotFound(w, r)
		return
	}
	t, err := a.store.Thread(r.Context(), r.PathValue("id"), u.ID)
	if err == nil {
		_, err = a.participant(r, t.PageID, u)
	}
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	a.config.ChatReplay(w, a.checkChatStream(r, u.ID), u, t)
}

func (a *app) checkChatStream(r *http.Request, userID string) *http.Request {
	session := requestSession(r)
	return chatrun.WithStreamAccess(r, func(ctx context.Context) bool {
		u, _, err := a.store.SessionUser(ctx, session.hash[:], time.Now().UTC())
		return err == nil && u.Approved && u.ID == userID
	})
}

func (a *app) runThread(w http.ResponseWriter, r *http.Request, u store.User) {
	t, err := a.store.Thread(r.Context(), r.PathValue("id"), u.ID)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	p, err := a.participant(r, t.PageID, u)
	if err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	if r.PathValue("slug") != "" {
		requested, err := a.sharedPage(r)
		if err != nil || requested.ID != p.ID {
			a.fail(w, r, u, store.ErrNotFound, "/")
			return
		}
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		http.Error(w, requestLanguage(r).T("Content-Type must be application/json", "Content-Type 必须为 application/json"), http.StatusUnsupportedMediaType)
		return
	}
	if a.config.Chat == nil {
		w.Header().Set("X-Cave-Run-Rejected", "1")
		http.Error(w, requestLanguage(r).T("Chat is unavailable", "对话功能暂不可用"), http.StatusServiceUnavailable)
		return
	}
	if id := r.Header.Get("X-Cave-Run-ID"); id != "" && !revisionID(id) {
		http.Error(w, "Invalid chat run ID.", http.StatusBadRequest)
		return
	}
	provider, source, ok := a.selectRunProvider(w, r, u)
	if !ok {
		return
	}
	// Edits to an out-of-date draft could never be submitted or applied.
	draft, err := a.store.GetDraft(r.Context(), p.ID, u.ID)
	if err == nil {
		// Read live after ensuring the draft exists, as in loadEditor.
		p, err = a.store.GetPage(r.Context(), p.ID)
	}
	if err != nil {
		a.fail(w, r, u, err, pagePath(p))
		return
	}
	if draft.BaseID != p.LiveID {
		lang := requestLanguage(r)
		msg := lang.T("Your draft is out of date. Restart it from the latest live version before sending.", "草稿已过期。请先从最新线上版本重新创建草稿，再发送消息。")
		if p.Kind == "shared" {
			msg = lang.T("Your draft is out of date. Reload the editor if needed, then rebase onto the latest live version.", "草稿已过期。请在需要时刷新编辑器，再变基到最新线上版本。")
		}
		http.Error(w, msg, http.StatusPreconditionFailed)
		return
	}
	session := requestSession(r)
	r = chatrun.WithDraftAuthority(r, func(ctx context.Context, action func() error) error {
		return a.withActiveSession(ctx, session, u.ID, action)
	})
	a.config.Chat(w, a.checkChatStream(r, u.ID), u, t, provider, source)
}

func (a *app) selectRunProvider(w http.ResponseWriter, r *http.Request, u store.User) (ai.Provider, string, bool) {
	session := requestSession(r)
	// Recheck at provider selection, ordered with logout and credential changes.
	// A revoked session must not be mistaken for an authenticated default one.
	a.keyChanges.Lock()
	currentUser, expiry, err := a.store.SessionUser(r.Context(), session.hash[:], time.Now().UTC())
	session.expires = expiry
	if errors.Is(err, store.ErrNotFound) || err == nil && (currentUser.ID != u.ID || !currentUser.Approved || !expiry.After(time.Now().UTC())) {
		a.keyChanges.Unlock()
		http.Error(w, requestLanguage(r).T("Sign in again to chat", "请重新登录后再发送消息"), http.StatusUnauthorized)
		return nil, "", false
	}
	var credential aiCredential
	var selection string
	if err == nil {
		credential, selection, err = a.chatSelection(r.Context(), session, currentUser)
	}
	a.keyChanges.Unlock()
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return nil, "", false
	}
	// Refuse stale tabs after a credential is added, removed, or replaced.
	// Requests without a selection can only use the default Cave provider.
	expected := r.Header.Get("X-Cave-AI-Selection")
	if expected == "" {
		expected = defaultChatProvider
	}
	if selection == defaultChatProvider && a.config.DefaultAIProfile == "off" {
		http.Error(w, requestLanguage(r).T("No AI credential is connected. Add an API key or Codex access token in AI settings.", "尚未连接 AI 凭据。请在 AI 设置中添加 API 密钥或 Codex 访问令牌。"), http.StatusPreconditionFailed)
		return nil, "", false
	}
	if expected != selection {
		http.Error(w, requestLanguage(r).T("Your AI provider changed. Reload the page and check AI settings before sending again.", "AI 提供方已发生变化。请刷新页面并检查 AI 设置后再发送。"), http.StatusPreconditionFailed)
		return nil, "", false
	}
	if credential.expired() {
		http.Error(w, requestLanguage(r).T("Your Codex access token expired. Replace or remove it in AI settings.", "Codex 访问令牌已过期。请在 AI 设置中更换或移除令牌。"), http.StatusPreconditionFailed)
		return nil, "", false
	}
	if credential.remembered && a.config.RememberedKeys == nil {
		http.Error(w, requestLanguage(r).T("Your saved AI credential is unavailable. Remove it in AI settings or contact the server admin.", "已保存的 AI 凭据不可用。请在 AI 设置中移除，或联系站点管理员。"), http.StatusPreconditionFailed)
		return nil, "", false
	}
	var provider ai.Provider
	if credential.kind != "" {
		model, err := a.modelFor(r.Context(), u.ID, credential.kind)
		if err != nil {
			a.fail(w, r, u, err, personalPath)
			return nil, "", false
		}
		if credential.kind == sharedAccount {
			if allowance, err := a.store.SharedAllowance(r.Context(), u.ID); err != nil || allowance.Exhausted() {
				if err != nil {
					a.fail(w, r, u, err, personalPath)
				} else {
					http.Error(w, requestLanguage(r).T("You’ve used this week’s shared account tokens. Ask a root admin to raise your cap, or add your own credential in AI settings.", "你本周的共享账户 token 已用完。请联系站点管理员提高上限，或在 AI 设置中添加自己的凭据。"), http.StatusPreconditionFailed)
				}
				return nil, "", false
			}
			provider = sharedRun{store: a.store, userID: u.ID, session: session, provider: a.config.Shared.Provider(model)}
		} else {
			provider = credentialRun{selection: selection, model: model, newProvider: a.config.providerFor,
				resolve: func(ctx context.Context) (aiCredential, string, error) {
					return a.turnCredential(ctx, session, u.ID, selection)
				}}
		}
	}
	return provider, string(credential.kind), true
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
	back := draftPath(p, "")
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid revision form.", back)
		return
	}
	t, err := a.pageThread(r, p.ID, u, r.PostForm.Get("thread_id"))
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	back = draftPath(p, t.ID)
	// Do not fetch the latest draft or rewrite these IDs. The store atomically
	// compares the revision shown to the participant with the current draft.
	d := store.Draft{PageID: p.ID, UserID: u.ID, BaseID: r.PostForm.Get("base_id"), HeadID: r.PostForm.Get("head_id")}
	action := r.PathValue("action")
	switch action {
	case "submit", "apply", "publish", "cancel", "undo", "restart":
	default:
		a.fail(w, r, u, store.ErrNotFound, back)
		return
	}
	if !revisionID(d.BaseID) || !revisionID(d.HeadID) {
		a.problem(w, r, http.StatusBadRequest, u, "Select a valid base and draft revision.", back)
		return
	}
	if p.Kind == "shared" && (action == "apply" || action == "cancel") {
		d.SavedID = r.PostForm.Get("saved_id")
		if len(r.PostForm["saved_id"]) != 1 || (d.SavedID != "" && !revisionID(d.SavedID)) {
			a.problem(w, r, http.StatusBadRequest, u, "Invalid revision form.", back)
			return
		}
	}
	var notice string
	switch action {
	case "submit":
		err = a.withActiveSession(ctx, requestSession(r), u.ID, func() error {
			_, err := a.store.Submit(ctx, d)
			return err
		})
		notice = "submitted"
	case "apply":
		err = a.withActiveSession(ctx, requestSession(r), u.ID, func() error {
			_, err := a.store.SaveDraftCheckpoint(ctx, d)
			return err
		})
		notice = "applied"
	case "publish", "cancel":
		expected := r.PostForm.Get("published_id")
		if len(r.PostForm["published_id"]) != 1 || (expected != "" && !revisionID(expected)) {
			a.problem(w, r, http.StatusBadRequest, u, "Invalid revision form.", back)
			return
		}
		err = a.withActiveSession(ctx, requestSession(r), u.ID, func() error {
			if action == "publish" {
				notice = "published"
				return a.store.PublishPersonal(ctx, d, expected)
			}
			cancel := a.store.CancelPersonalChanges
			if p.Kind == "shared" {
				cancel = a.store.CancelSharedChanges
			}
			restoredPublished, err := cancel(ctx, d, expected)
			notice = "cancelled-to-save"
			if restoredPublished {
				notice = "cancelled-to-public"
			}
			return err
		})
	case "undo":
		err = a.store.UndoAIEdit(ctx, d)
		notice = "undone"
	case "restart":
		if r.PostForm.Get("confirmation") != "discard" {
			a.problem(w, r, http.StatusBadRequest, u, "Confirm that you want to discard the stale draft edits.", back)
			return
		}
		_, err = a.store.RestartDraft(ctx, p.ID, u.ID, d.HeadID)
		notice = "restarted"
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	if action == "publish" {
		back = pagePath(p)
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, back+sep+"notice="+notice, http.StatusSeeOther)
}

func proposalViewerID(u store.User) string {
	if u.Approved {
		return u.ID
	}
	return ""
}

// communityPage authorizes the proposal surface, not the page editor.
func (a *app) communityPage(r *http.Request, pageID string, u store.User) (store.Page, error) {
	return a.store.ProposalPage(r.Context(), pageID, proposalViewerID(u))
}

// proposals lists submissions for the exact page and gives current admins
// a separate queue for the first publication of its immediate children.
func (a *app) proposals(w http.ResponseWriter, r *http.Request, u store.User) {
	p, err := a.communityPage(r, r.PathValue("pageID"), u)
	v := proposalsView{Page: p, PagePath: pagePath(p)}
	if err == nil {
		v.Proposals, err = a.store.ProposalsForViewer(r.Context(), p.ID, proposalViewerID(u))
	}
	if err == nil {
		v.Admin, err = a.pageAdmin(r, p, u)
	}
	if err == nil && v.Admin && !p.IsUnpublished() {
		v.PendingChildren, err = a.store.PendingUnpublishedChildren(r.Context(), p.ID, u.ID)
	}
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	a.render(w, r, http.StatusOK, "proposals", view{Title: requestLanguage(r).T("Proposals · ", "提案 · ") + p.Title, User: u, Data: v})
}

func (a *app) review(w http.ResponseWriter, r *http.Request, u store.User) {
	ctx, pageID, proposalID := r.Context(), r.PathValue("pageID"), r.PathValue("proposalID")
	if !revisionID(pageID) || !revisionID(proposalID) {
		a.fail(w, r, u, store.ErrNotFound, "/directory")
		return
	}
	p, err := a.communityPage(r, pageID, u)
	if err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := reviewPath(p.ID)
	proposal, err := a.store.ReviewProposalForViewer(ctx, p.ID, proposalID, proposalViewerID(u))
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	admin, err := a.pageAdmin(r, p, u)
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
	reviewURL, backURL := proposalNavigation(r, p, proposal.ID)
	discussion, err := a.loadProposalDiscussion(r, proposal, u, reviewURL)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	pageURL := pagePath(p)
	if p.IsUnpublished() {
		pageURL = ""
		if p.MayEdit(proposalViewerID(u)) {
			pageURL = editorPath(p.ID)
		}
	}
	v := reviewView{
		Page: p, Proposal: proposal, Discussion: discussion, Diff: draft.Diff(base.Files, candidate.Files),
		BaseFiles: before, NewFiles: after, AddedImages: added,
		PreviewURL: previewURL, ImagePrefix: strings.TrimSuffix(previewURL, "index.html"), Stale: proposal.BaseID != p.LiveID,
		ReviewURL: reviewURL, BackURL: backURL, PagePath: pageURL, Admin: admin,
	}
	a.render(w, r, http.StatusOK, "review", view{Title: "Review proposal", User: u, Data: v, ExternalApps: v.PreviewURL != ""})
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

func proposalNavigation(r *http.Request, p store.Page, proposalID string) (reviewURL, backURL string) {
	backURL = reviewPath(p.ID)
	reviewURL = backURL + "/" + proposalID
	if r.URL.Query().Get("from") != string(boardEditor) {
		return
	}
	from, back := url.Values{"from": {string(boardEditor)}}, url.Values{"panel": {"admin"}}
	if r.URL.Query().Get("view") == "draft" {
		from.Set("view", "draft")
		back.Set("view", "draft")
	}
	if t := r.URL.Query().Get("thread"); revisionID(t) {
		from.Set("thread", t)
		back.Set("thread", t)
	}
	return reviewURL + "?" + from.Encode(), pagePath(p) + "?" + back.Encode()
}

func (a *app) removeProposal(w http.ResponseWriter, r *http.Request, u store.User) {
	pageID, proposalID := r.PathValue("pageID"), r.PathValue("proposalID")
	if !revisionID(pageID) || !revisionID(proposalID) {
		a.fail(w, r, u, store.ErrNotFound, "/directory")
		return
	}
	if _, err := a.communityPage(r, pageID, u); err != nil {
		a.fail(w, r, u, err, "/directory")
		return
	}
	back := reviewPath(pageID)
	if err := a.store.RemoveProposal(r.Context(), pageID, proposalID, u.ID); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) decide(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid review form.", personalPath)
		return
	}
	candidateID := r.PostForm.Get("candidate_id")
	decision := r.PostForm.Get("decision")
	if decision != "approve" && decision != "reject" {
		a.problem(w, r, http.StatusBadRequest, u, "Choose approve or reject.", personalPath)
		return
	}
	// Authorize the page before reading the proposal, and use canonical IDs
	// for the redirect rather than untrusted path segments.
	ctx := r.Context()
	page, err := a.communityPage(r, r.PathValue("pageID"), u)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	p, err := a.store.ReviewProposalForViewer(ctx, page.ID, r.PathValue("proposalID"), u.ID)
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	back, _ := proposalNavigation(r, page, p.ID)
	if len(r.PostForm["candidate_id"]) != 1 || !revisionID(candidateID) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid review form.", back)
		return
	}
	if err := a.withActiveSession(ctx, requestSession(r), u.ID, func() error {
		return a.store.Decide(ctx, p.PageID, p.ID, u.ID, candidateID, decision == "approve")
	}); err != nil {
		if errors.Is(err, store.ErrProposalChanged) {
			lang := requestLanguage(r)
			a.problem(w, r, http.StatusConflict, u, lang.T("This proposal changed since you opened it. Review the current version before deciding.", "此提案在打开后已更新。请先查看当前版本再决定。"), back)
			return
		}
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
