// Package web serves Cave's trusted HTML and authenticates browser actions.
// Generated page files and chat execution belong to the injected services.
package web

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/link"
	"github.com/OxQuasar/cave/internal/store"
)

type Config struct {
	AppURL, PreviewURL string
	Mailer             func(to, subject, body string) error
	Log                *slog.Logger
	PreviewLink        func(pageID, revisionID string) string
	CandidateLink      func(pageID string, candidate store.MergeCandidate) string
	// Chat runs a thread with the member's own provider, labelled by its usage
	// source, or with the default provider when that is nil.
	Chat             func(w http.ResponseWriter, r *http.Request, u store.User, t store.Thread, provider ai.Provider, source string)
	ChatReplay       func(w http.ResponseWriter, r *http.Request, u store.User, t store.Thread)
	DefaultAIProfile string
	Shared           *SharedAI            // nil when no shared account is configured
	RememberedKeys   *RememberedKeyCipher // nil when remembering personal AI credentials is disabled
	RequireApproval  bool
	// TrustProxyClientIP requires a private listener behind a proxy that
	// appends the actual client IP to X-Forwarded-For.
	TrustProxyClientIP bool
	WebSearchEnabled   bool
	providerFor        func(aiCredential) ai.Provider // Allows a local fixture without changing the public endpoints.
}

//go:embed templates/*.html static
var assets embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"pair": pair, "tokens": tokens, "deletionForm": deletionFormView, "utc": utc, "chatTime": chatTime, "storageURL": storageFrameURL, "pagePostsPath": pagePostsPath, "postEntry": postEntry,
	"bookmarkHref": bookmarkHref, "blockedLinkSchemes": func() string { return link.BlockedSchemes }, "sourcePath": sourcePath,
	"passwordMinLength": func() int { return passwordMinLength },
}).ParseFS(assets, "templates/*.html"))

// tokens formats a token count compactly, like the chat status line.
func tokens(n int64) string {
	if n >= 1_000_000 {
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + "M"
	}
	return strconv.FormatFloat(float64(n)/1e3, 'f', 1, 64) + "K"
}

type app struct {
	store                *store.Store
	config               Config
	origin, preview, csp string
	cookieName           string
	secure               bool
	credentials          aiCredentials
	keyChanges           sync.Mutex // Orders key saves against session revocation.
	emailLimit           loginLimiter
	signupIPLimit        emailIPLimiter
	resetIPLimit         emailIPLimiter
	passwordLimit        passwordLimiter
}

type view struct {
	Lang                 language
	LangENURL, LangZHURL string
	Next                 string // Allowlisted login continuation key.
	Screen               string
	Title                string
	User                 store.User
	Message              string
	Back                 string
	PersonalTab          string
	NotificationCount    int    // Unread notices and pending actions, for the header.
	PendingEntries       int    // Entry requests awaiting review, visible only to root admins.
	ExternalApps         bool   // The page hosts a Cave preview with app launchers.
	PreviewOrigin        string // Trusted public reader origin for canvas navigation.
	Data                 any
}

func New(s *store.Store, c Config) http.Handler {
	if c.Log == nil {
		c.Log = slog.Default()
	}
	if c.providerFor == nil {
		c.providerFor = providerFor
	}
	a := &app{store: s, config: c}
	if err := a.configure(); err != nil {
		c.Log.Error("invalid Cave web configuration", "error", err)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			securityHeaders(w, "default-src 'none'; frame-ancestors 'none'")
			http.Error(w, requestLanguage(r).T("Cave is unavailable", "Cave 暂不可用"), http.StatusServiceUnavailable)
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/{asset...}", a.static)
	mux.HandleFunc("GET /{$}", a.route(false, a.home))
	mux.HandleFunc("GET /directory", a.route(false, a.directory))
	mux.HandleFunc("GET "+newCommunityPath, a.route(true, a.newCommunity))
	mux.HandleFunc("POST "+newCommunityPath, a.route(true, a.createCommunity))
	mux.HandleFunc("GET /about", a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
		a.render(w, r, http.StatusOK, "about", view{Title: requestLanguage(r).T("About Cave", "关于 Cave"), User: u})
	}))
	a.registerForum(mux)
	a.registerPagePosts(mux)
	a.registerDirectMessages(mux)
	mux.HandleFunc("GET "+accountPath, a.route(true, a.accountSettings))
	mux.HandleFunc("POST "+accountPath, a.route(true, a.saveProfile))
	mux.HandleFunc("GET "+usersPath, a.route(false, a.users))
	mux.HandleFunc("POST "+usersPath+"/{userID}/email", a.route(true, a.revealMemberEmail))
	mux.HandleFunc("GET /members/{userID}", a.route(false, a.memberProfile))
	mux.HandleFunc("GET /help/agent", a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
		a.render(w, r, http.StatusOK, "agentGuide", view{Title: requestLanguage(r).T("Agent API guide", "Agent API 指南"), User: u})
	}))
	a.registerAuth(mux)
	a.registerEntry(mux)
	a.registerAdmin(mux)
	a.registerPresence(mux)
	a.registerDeletions(mux)
	mux.HandleFunc("GET /hacker-house", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sharedPath("hacker-house"), http.StatusPermanentRedirect)
	})
	const community = "/shared/{slug}"
	const subpage = community + "/p/{subpage}"
	for _, surface := range []string{community, subpage} {
		mux.HandleFunc("GET "+surface, a.route(false, a.board))
		mux.HandleFunc("POST "+surface+"/subpages", a.route(true, a.createSubpage))
		mux.HandleFunc("POST "+surface+"/ai-model", a.route(true, a.boardCredential(a.saveModel)))
		mux.HandleFunc("POST "+surface+"/threads/{id}/run", a.route(true, a.runThread))
		mux.HandleFunc("POST "+surface+"/agent/pair", a.route(true, a.pairAgent))
		mux.HandleFunc("POST "+surface+"/agent/disconnect", a.route(true, a.disconnectAgent))
		mux.HandleFunc("POST "+surface+"/agent/disconnect/{connectionID}", a.route(true, a.disconnectAgent))
		mux.HandleFunc("GET "+surface+"/agent/events", a.route(true, a.watchAgent))
	}
	mux.HandleFunc("GET /shared/{slug}/members", a.route(false, a.communityMembers))
	mux.HandleFunc("POST /shared/{slug}/members", a.route(true, a.changeCommunityMembership))
	mux.HandleFunc("POST /shared/{slug}/admins/{userID}", a.route(true, a.changeCommunityAdmin))
	mux.HandleFunc("GET /shared/{slug}/join", a.route(false, a.communityJoin))
	mux.HandleFunc("POST /shared/{slug}/membership", a.route(true, a.saveCommunityOpenJoin))
	mux.HandleFunc("GET /shared/{slug}/invite", a.route(true, a.communityInviteForm))
	mux.HandleFunc("POST /shared/{slug}/invite", a.route(true, a.inviteCommunityMember))
	mux.HandleFunc("POST /shared/{slug}/name", a.route(true, a.saveCommunityName))
	mux.HandleFunc("POST /shared/{slug}/about", a.route(true, a.saveCommunityAbout))
	for _, c := range []struct {
		path string
		save userHandler
		kind credentialKind
	}{
		{"/openai-key", a.saveOpenAIKey, openAIKey},
		{"/anthropic-key", a.saveAnthropicKey, anthropicKey},
		{"/deepseek-key", a.saveDeepSeekKey, deepSeekKey},
		{"/codex-token", a.saveCodexToken, codexToken},
	} {
		for _, surface := range []string{community, subpage} {
			mux.HandleFunc("POST "+surface+c.path, a.route(true, a.boardCredential(c.save)))
			mux.HandleFunc("POST "+surface+c.path+"/remove", a.route(true, a.boardCredential(a.removeCredential(c.kind))))
		}
		mux.HandleFunc("POST "+personalPath+c.path, a.route(true, c.save))
		mux.HandleFunc("POST "+personalPath+c.path+"/remove", a.route(true, a.removeCredential(c.kind)))
	}
	mux.HandleFunc("POST "+personalPath+"/ai-model", a.route(true, a.saveModel))
	mux.HandleFunc("GET "+personalPath, a.route(true, a.personal))
	mux.HandleFunc("GET "+personalLinksPath, a.route(true, a.personalLinks))
	mux.HandleFunc("POST "+personalLinksPath, a.route(true, a.saveBookmark))
	mux.HandleFunc("POST "+personalLinksPath+"/{bookmarkID}", a.route(true, a.saveBookmark))
	mux.HandleFunc("GET "+aiSettings, a.route(true, a.personalSettings))
	mux.HandleFunc("POST /personal/agent/pair", a.route(true, a.pairAgent))
	mux.HandleFunc("POST /personal/agent/disconnect", a.route(true, a.disconnectAgent))
	mux.HandleFunc("POST /personal/agent/disconnect/{connectionID}", a.route(true, a.disconnectAgent))
	mux.HandleFunc("GET /personal/agent/events", a.route(true, a.watchAgent))
	mux.HandleFunc("POST /api/agent/exchange", a.exchangeAgent)
	mux.HandleFunc("GET /api/agent/status", a.agentStatus)
	mux.HandleFunc("POST /api/agent/subpages", a.agentCreateSubpage)
	mux.HandleFunc("POST /api/agent/messages", a.agentMessage)
	mux.HandleFunc("POST /api/agent/rebase", a.rebaseAgentTurn)
	mux.HandleFunc("POST /api/agent/finish", a.finishAgentTurn)
	mux.HandleFunc("POST /api/agent/save", a.agentDraftAction)
	mux.HandleFunc("POST /api/agent/prepare-submission", a.agentDraftAction)
	mux.HandleFunc("POST /api/agent/submit", a.agentDraftAction)
	mux.HandleFunc("POST /api/agent/approve", a.agentApproveProposal)
	mux.HandleFunc("GET /pages/{pageID}/draft/submission", a.route(true, a.draftSubmission))
	mux.HandleFunc("POST /pages/{pageID}/draft/submission", a.route(true, a.draftSubmission))
	mux.HandleFunc("GET /pages/{pageID}/editor", a.route(true, a.editor))
	mux.HandleFunc("GET /pages/{pageID}/source/{version}", a.route(true, a.downloadSource))
	mux.HandleFunc("POST /pages/{pageID}/images", a.route(true, a.uploadImage))
	mux.HandleFunc("GET /pages/{pageID}/threads", a.route(true, a.chatPanel))
	mux.HandleFunc("POST /pages/{pageID}/threads", a.route(true, a.createThread))
	mux.HandleFunc("POST /pages/{pageID}/threads/{id}/delete", a.route(true, a.deleteThread))
	mux.HandleFunc("GET /threads/{id}", a.route(true, a.thread))
	mux.HandleFunc("POST /threads/{id}/run", a.route(true, a.runThread))
	mux.HandleFunc("GET /threads/{id}/runs/{runID}", a.withUser(a.replayThread))
	mux.HandleFunc("POST /pages/{pageID}/draft/rebase", a.route(true, a.rebaseDraft))
	mux.HandleFunc("POST /pages/{pageID}/draft/{action}", a.route(true, a.draftAction))
	mux.HandleFunc("GET /pages/{pageID}/proposals", a.route(false, a.proposals))
	mux.HandleFunc("GET /pages/{pageID}/proposals/{proposalID}", a.route(false, a.review))
	mux.HandleFunc("POST /pages/{pageID}/proposals/{proposalID}", a.route(true, a.decide))
	mux.HandleFunc("POST /pages/{pageID}/proposals/{proposalID}/remove", a.route(true, a.removeProposal))
	mux.HandleFunc("POST /pages/{pageID}/proposals/{proposalID}/like", a.route(true, a.proposalLike))
	mux.HandleFunc("POST /pages/{pageID}/proposals/{proposalID}/comments", a.route(true, a.proposalComment))
	mux.HandleFunc("POST /pages/{pageID}/proposals/{proposalID}/comments/{commentID}/hide", a.route(true, a.hideProposalComment))
	return a.protect(mux)
}

func (a *app) configure() error {
	u, err := parseOrigin(a.config.AppURL)
	if err != nil {
		return fmt.Errorf("AppURL must be an HTTP(S) origin")
	}
	a.origin = u.String()
	a.secure = u.Scheme == "https"
	a.cookieName = "__Host-cave_session"
	if !a.secure {
		host := u.Hostname()
		if host != "localhost" && host != "127.0.0.1" {
			return fmt.Errorf("AppURL requires HTTPS except on loopback")
		}
		a.cookieName = "cave_session"
	}
	frameSrc := "'none'"
	if a.config.PreviewURL != "" {
		p, err := parseOrigin(a.config.PreviewURL)
		if err != nil || p.Hostname() == u.Hostname() {
			return fmt.Errorf("PreviewURL must be an HTTP(S) origin on a separate host")
		}
		if a.secure && p.Scheme != "https" {
			return fmt.Errorf("an HTTPS AppURL requires an HTTPS PreviewURL")
		}
		a.preview = p.String()
		frameSrc = a.preview
	}
	a.csp = "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; " +
		"script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; frame-src " + frameSrc
	return nil
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func parseOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, errors.New("invalid HTTP origin")
	}
	host, port, hasPort := strings.Cut(strings.ToLower(u.Host), ":")
	if host != "127.0.0.1" {
		labels := strings.Split(host, ".")
		for _, label := range labels {
			if !dnsLabel.MatchString(label) {
				return nil, errors.New("invalid host")
			}
		}
		// Reject alternate numeric IPv4 spellings that browsers normalize to
		// the same cookie host (e.g. 127.1 or 0x7f000001).
		if len(host) > 253 || labels[len(labels)-1][0] < 'a' {
			return nil, errors.New("invalid host")
		}
	}
	// Browser Origin serialization omits a default port.
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("invalid port")
		}
		if !(u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80) {
			host += ":" + strconv.FormatUint(n, 10)
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

func securityHeaders(w http.ResponseWriter, csp string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	// Browsers send a non-opaque Origin on same-origin HTML form POSTs. The
	// separate preview host and public contact links receive no Referer.
	w.Header().Set("Referrer-Policy", "same-origin")
}

func (a *app) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w, a.csp)
		// A revision can reference a remote image that redirects here. Only
		// static assets are meant to be loaded as images on the trusted origin.
		if r.Header.Get("Sec-Fetch-Dest") == "image" && !strings.HasPrefix(r.URL.Path, "/static/") {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			origins := r.Header.Values("Origin")
			if len(origins) != 1 || origins[0] != a.origin {
				http.Error(w, requestLanguage(r).T("A same-origin request is required", "请求必须来自当前站点"), http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type userHandler func(http.ResponseWriter, *http.Request, store.User)

// Member routes require approval; a verified applicant can only use public
// routes, Enter, and sign out. Nothing wraps the ResponseWriter (SSE flushes).
func (a *app) route(memberRequired bool, h userHandler) http.HandlerFunc {
	if !memberRequired {
		return a.withUser(h)
	}
	return a.sessionRoute(func(w http.ResponseWriter, r *http.Request, u store.User) {
		if !u.Approved {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, entryPath, http.StatusSeeOther)
			} else {
				http.Error(w, requestLanguage(r).T("Cave membership is required.", "此操作仅限 Cave 成员。"), http.StatusForbidden)
			}
			return
		}
		h(w, r, u)
	})
}

func (a *app) sessionRoute(h userHandler) http.HandlerFunc {
	return a.withUser(func(w http.ResponseWriter, r *http.Request, u store.User) {
		if u.ID == "" {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				http.Error(w, requestLanguage(r).T("Sign in to Cave first.", "请先登录 Cave。"), http.StatusUnauthorized)
			}
			return
		}
		h(w, r, u)
	})
}

func (a *app) withUser(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lang := chosenLanguage(r); lang != "" {
			http.SetCookie(w, &http.Cookie{Name: languageCookie, Value: string(lang), Path: "/",
				MaxAge: 365 * 24 * 60 * 60, HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode})
		}
		r, u, err := a.authenticate(r)
		if err != nil {
			a.fail(w, r, u, err, "")
			return
		}
		h(w, r, u)
	}
}

func (a *app) static(w http.ResponseWriter, r *http.Request) {
	asset := r.PathValue("asset")
	file, err := fs.Stat(assets, "static/"+asset)
	if err != nil || !file.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if asset == "vendor/alpine-csp-3.17.5.min.js" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeFileFS(w, r, assets, "static/"+asset)
}

func (a *app) render(w http.ResponseWriter, r *http.Request, status int, name string, v view) {
	v.Screen = name
	if v.ExternalApps {
		v.PreviewOrigin = a.preview
	}
	v.Lang = requestLanguage(r)
	v.LangENURL, v.LangZHURL = languageLinks(r, v)
	if name != "board" { // A community page title is supplied by its author.
		v.Title = v.Lang.Message(v.Title)
	}
	v.Message = v.Lang.Message(v.Message)
	if v.User.Approved {
		counts, err := a.store.CountNotifications(r.Context(), v.User.ID)
		if err != nil {
			a.config.Log.Error("count notifications", "error", err)
		} else {
			v.NotificationCount = counts.Unread + counts.PendingEntries + counts.PendingInvites
			v.PendingEntries = counts.PendingEntries
		}
	}
	w.Header().Set("Content-Language", string(v.Lang))
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, v); err != nil {
		a.config.Log.Error("render Cave template", "template", name, "error", err)
		http.Error(w, requestLanguage(r).T("Cave could not render this page", "Cave 未能显示此页面"), http.StatusInternalServerError)
		return
	}
	csp := a.csp
	if name == "rebase" && a.preview != "" {
		// The compare screen checks that its temporary preview can be loaded.
		csp = strings.Replace(csp, "connect-src 'self';", "connect-src 'self' "+a.preview+";", 1)
	}
	if v.ExternalApps && a.preview != "" {
		// Only views with a Cave preview can open the external-app panel.
		// HTTPS is added to the final, frame-src directive, not to script-src or connect-src.
		csp += " https:"
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (a *app) fail(w http.ResponseWriter, r *http.Request, u store.User, err error, back string) {
	status, message := http.StatusInternalServerError, "Cave could not complete the request."
	switch {
	case errors.Is(err, store.ErrNotFound):
		status, message = http.StatusNotFound, "This item does not exist or is not available to you."
	case errors.Is(err, store.ErrForbidden):
		status, message = http.StatusForbidden, "You do not have permission to do that."
	case errors.Is(err, store.ErrConflict):
		status, message = http.StatusConflict, "This action no longer matches the current state, or there are no new changes. Reload and check the revision before trying again."
	default:
		a.config.Log.Error("Cave request failed", "route", r.Pattern, "error", err)
	}
	a.problem(w, r, status, u, message, back)
}

func (a *app) problem(w http.ResponseWriter, r *http.Request, status int, u store.User, message, back string) {
	a.render(w, r, status, "problem", view{Title: http.StatusText(status), User: u, Message: message, Back: back})
}

func readForm(w http.ResponseWriter, r *http.Request) bool {
	// Read only submitted controls, never query parameters with the same names.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	return r.ParseForm() == nil
}
