package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

const (
	openAIKeyPath       = personalPath + "/openai-key"
	anthropicKeyPath    = personalPath + "/anthropic-key"
	codexTokenPath      = personalPath + "/codex-token"
	aiSettings          = personalPath + "/ai-settings"
	maxCredentials      = 1024
	defaultChatProvider = "default"
	codexExpired        = "codex-expired" // Status of a Codex token past its expiry.
)

// credentialKind names a credential type. It doubles as the source label in
// the usage log, so keep the values stable.
type credentialKind string

const (
	openAIKey    credentialKind = "openai-key"
	anthropicKey credentialKind = "anthropic-key"
	deepSeekKey  credentialKind = "deepseek-key"
	codexToken   credentialKind = "codex"
)

// Accept project and legacy API keys, not OAuth tokens or arbitrary headers.
// Saving checks syntax only; the provider authenticates the first chat request.
var (
	skKeyPattern        = regexp.MustCompile(`^sk-[A-Za-z0-9_-]+$`)
	anthropicKeyPattern = regexp.MustCompile(`^sk-ant-api[0-9]{2}-[A-Za-z0-9_-]+$`)
)

// aiCredentials belongs to one app process. Credentials are never part of a
// user record, transcript, preview, or cookie. Each Cave session has at most
// one, of any kind.
type aiCredentials struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*credentialEntry
}

type aiCredential struct {
	kind       credentialKind
	value      string    // Emptied when a Codex token expires.
	account    string    // Optional account header for a Codex token.
	expires    time.Time // Nonzero only for a Codex token.
	model      ai.Model  // The member's model, set for each run; never stored here.
	remembered bool      // Account-level DeepSeek key; never cached in aiCredentials.
}

type credentialEntry struct {
	aiCredential
	version string // Non-secret selection version, independent of credential material.
	timer   *time.Timer
	purge   *time.Timer
}

// status is the non-secret state shown in AI settings and the chat dock.
func (c aiCredential) status() string {
	if c.kind == codexToken && c.value == "" {
		return codexExpired
	}
	return string(c.kind)
}

func providerFor(c aiCredential) ai.Provider {
	switch c.kind {
	case codexToken:
		return ai.OpenAICodex(c.value, c.account).With(c.model)
	case anthropicKey:
		return ai.Anthropic(c.value).With(c.model)
	case deepSeekKey:
		return ai.AnthropicCompatible(ai.DeepSeekBaseURL, c.value, "", "disabled").With(c.model)
	default:
		return ai.OpenAI(c.value).With(c.model)
	}
}

// modelsFor lists the models a credential kind can switch between.
func (a *app) modelsFor(kind credentialKind) []ai.Model {
	switch kind {
	case openAIKey:
		return ai.OpenAIModels
	case anthropicKey:
		return ai.AnthropicModels
	case deepSeekKey:
		return ai.DeepSeekModels
	case codexToken:
		return ai.CodexModels
	case sharedAccount:
		if a.config.Shared != nil {
			return a.config.Shared.Models
		}
	}
	return nil
}

// modelFor returns the model chosen for a kind: the root admin's for the
// shared account, the member's own otherwise, or the list default.
func (a *app) modelFor(ctx context.Context, userID string, kind credentialKind) (ai.Model, error) {
	var id string
	var err error
	if kind == sharedAccount {
		id, err = a.store.SharedModel(ctx)
	} else {
		id, err = a.store.ModelChoice(ctx, userID, string(kind))
	}
	m, _ := ai.FindModel(a.modelsFor(kind), id)
	return m, err
}

// credentialRun resolves the same credential before every model turn.
// Revoking it does not undo an already-started request, but it prevents
// later turns of the run.
type credentialRun struct {
	resolve     func(context.Context) (aiCredential, string, error)
	selection   string
	model       ai.Model
	newProvider func(aiCredential) ai.Provider
}

func (p credentialRun) Turn(ctx context.Context, req ai.Request) (ai.Turn, error) {
	c, selection, err := p.resolve(ctx)
	if err != nil {
		return ai.Turn{}, err
	}
	if c.value == "" || selection != p.selection {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	c.model = p.model
	return p.newProvider(c).Turn(ctx, req)
}

func (k *aiCredentials) get(s sessionInfo) (aiCredential, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now().UTC()
	if s.expires.After(now) {
		if e := k.entries[s.hash]; e != nil {
			if !e.expires.IsZero() && !e.expires.After(now) {
				e.value = ""
			}
			return e.aiCredential, e.version
		}
	}
	return aiCredential{}, defaultChatProvider
}

func (k *aiCredentials) save(s sessionInfo, c aiCredential) bool {
	saved, _ := k.saveAfter(s, c, nil)
	return saved
}

// saveAfter installs a session key only after its optional storage change
// succeeds. An unsuccessful session save must not erase a remembered key.
func (k *aiCredentials) saveAfter(s sessionInfo, c aiCredential, beforeInstall func() error) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now().UTC()
	if !s.expires.After(now) || (!c.expires.IsZero() && !c.expires.After(now)) {
		return false, nil
	}
	if k.entries[s.hash] == nil && len(k.entries) >= maxCredentials {
		return false, nil
	}
	if beforeInstall != nil {
		if err := beforeInstall(); err != nil {
			return false, err
		}
	}
	k.delete(s.hash)
	if k.entries == nil {
		k.entries = make(map[[sha256.Size]byte]*credentialEntry)
	}
	e := &credentialEntry{aiCredential: c, version: rand.Text()}
	// Lock before starting the timers, so even an immediate expiry sees e.
	e.timer = time.AfterFunc(time.Until(s.expires), func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.entries[s.hash] == e {
			k.delete(s.hash)
		}
	})
	if !c.expires.IsZero() && c.expires.Before(s.expires) {
		e.purge = time.AfterFunc(time.Until(c.expires), func() {
			k.mu.Lock()
			defer k.mu.Unlock()
			if k.entries[s.hash] == e {
				// Keep a non-secret marker so expiry can't select Cave's default.
				e.value = ""
			}
		})
	}
	k.entries[s.hash] = e
	return true, nil
}

func (k *aiCredentials) remove(hash [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.delete(hash)
}

func (k *aiCredentials) removeKind(hash [sha256.Size]byte, kind credentialKind) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if e := k.entries[hash]; e != nil && e.kind == kind {
		k.delete(hash)
	}
}

// delete requires mu.
func (k *aiCredentials) delete(hash [sha256.Size]byte) {
	if e := k.entries[hash]; e != nil {
		e.timer.Stop()
		if e.purge != nil {
			e.purge.Stop()
		}
		e.value = ""
		delete(k.entries, hash)
	}
}

type credentialReturnKey struct{}

func credentialReturn(r *http.Request) string {
	if target, ok := r.Context().Value(credentialReturnKey{}).(string); ok {
		return target
	}
	return aiSettings
}

// readAPIKey reads exactly one submitted key field that matches pattern.
func readAPIKey(w http.ResponseWriter, r *http.Request, field string, pattern *regexp.Regexp) (string, bool) {
	if !readForm(w, r) {
		return "", false
	}
	values := r.PostForm[field]
	if len(values) != 1 {
		return "", false
	}
	key := strings.TrimSpace(values[0])
	return key, len(key) <= 512 && pattern.MatchString(key)
}

func (a *app) saveOpenAIKey(w http.ResponseWriter, r *http.Request, u store.User) {
	key, ok := readAPIKey(w, r, "api_key", skKeyPattern)
	if !ok || strings.HasPrefix(key, "sk-admin-") || strings.HasPrefix(key, "sk-ant-") {
		a.problem(w, r, http.StatusBadRequest, u, "Enter an OpenAI API key from the API dashboard, not an organization admin key or a ChatGPT sign-in token.", credentialReturn(r))
		return
	}
	a.saveCredential(w, r, u, aiCredential{kind: openAIKey, value: key})
}

func (a *app) saveAnthropicKey(w http.ResponseWriter, r *http.Request, u store.User) {
	key, ok := readAPIKey(w, r, "anthropic_key", anthropicKeyPattern)
	if !ok {
		a.problem(w, r, http.StatusBadRequest, u, "Enter an Anthropic API key from the Claude Console, not an admin key or a Claude sign-in token.", credentialReturn(r))
		return
	}
	a.saveCredential(w, r, u, aiCredential{kind: anthropicKey, value: key})
}

func (a *app) saveDeepSeekKey(w http.ResponseWriter, r *http.Request, u store.User) {
	key, ok := readAPIKey(w, r, "deepseek_key", skKeyPattern)
	if !ok || strings.HasPrefix(key, "sk-ant-") || strings.HasPrefix(key, "sk-proj-") || strings.HasPrefix(key, "sk-svcacct-") || strings.HasPrefix(key, "sk-admin-") {
		a.problem(w, r, http.StatusBadRequest, u, "Enter an API key from the DeepSeek Platform.", credentialReturn(r))
		return
	}
	remember := r.PostForm["remember"]
	if len(remember) == 0 {
		a.saveCredential(w, r, u, aiCredential{kind: deepSeekKey, value: key})
		return
	}
	back := credentialReturn(r)
	if len(remember) != 1 || remember[0] != "yes" {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid remember key option.", back)
		return
	}
	if a.config.RememberedKeys == nil {
		a.problem(w, r, http.StatusServiceUnavailable, u, "This Cave server cannot remember API keys.", back)
		return
	}
	s := requestSession(r)
	ciphertext := a.config.RememberedKeys.seal(u.ID, key)
	if err := a.changeCredential(r.Context(), s, u.ID, func() error {
		if err := a.store.SetRememberedDeepSeekKey(r.Context(), u.ID, ciphertext); err != nil {
			return err
		}
		a.credentials.remove(s.hash)
		return nil
	}); err != nil {
		a.credentialChangeError(w, r, u, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) saveCredential(w http.ResponseWriter, r *http.Request, u store.User, credential aiCredential) {
	s := requestSession(r)
	var beforeInstall func() error
	if credential.kind == deepSeekKey {
		// Replacing a remembered DeepSeek key without opting in removes the old copy.
		beforeInstall = func() error { return a.store.RemoveRememberedDeepSeekKey(r.Context(), u.ID) }
	}
	var saved bool
	err := a.changeCredential(r.Context(), s, u.ID, func() error {
		var err error
		saved, err = a.credentials.saveAfter(s, credential, beforeInstall)
		return err
	})
	if err != nil {
		a.credentialChangeError(w, r, u, err)
		return
	}
	if !saved {
		a.problem(w, r, http.StatusServiceUnavailable, u, "Cave could not save the credential for this session. Try again with a valid credential.", credentialReturn(r))
		return
	}
	http.Redirect(w, r, credentialReturn(r), http.StatusSeeOther)
}

func (a *app) credentialChangeError(w http.ResponseWriter, r *http.Request, u store.User, err error) {
	if errors.Is(err, store.ErrNotFound) {
		a.problem(w, r, http.StatusUnauthorized, u, "Sign in again to set an AI credential.", "/login")
		return
	}
	a.fail(w, r, u, err, credentialReturn(r))
}

// Parse the body before locking. Recheck the session under the same lock
// that revokes it so a delayed form submission cannot save a signed-out key.
func (a *app) changeCredential(ctx context.Context, s sessionInfo, userID string, change func() error) error {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	u, _, err := a.store.SessionUser(ctx, s.hash[:], time.Now().UTC())
	if err != nil {
		return err
	}
	if !u.Approved || u.ID != userID {
		return store.ErrForbidden
	}
	return change()
}

// saveModel switches the model of the member's own active credential.
func (a *app) saveModel(w http.ResponseWriter, r *http.Request, u store.User) {
	back := credentialReturn(r)
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Choose one of the listed models.", back)
		return
	}
	credential, _, err := a.chatSelection(r.Context(), requestSession(r), u)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	if credential.value == "" && !credential.remembered {
		a.problem(w, r, http.StatusBadRequest, u, "Connect your own API key or token before choosing a model.", back)
		return
	}
	m, ok := ai.FindModel(a.modelsFor(credential.kind), r.PostForm.Get("model"))
	if !ok {
		a.problem(w, r, http.StatusBadRequest, u, "Choose one of the listed models.", back)
		return
	}
	if err := a.store.SetModelChoice(r.Context(), u.ID, string(credential.kind), m.ID); err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) removeCredential(kind credentialKind) userHandler {
	return func(w http.ResponseWriter, r *http.Request, u store.User) {
		s := requestSession(r)
		if err := a.changeCredential(r.Context(), s, u.ID, func() error {
			if kind == deepSeekKey {
				if err := a.store.RemoveRememberedDeepSeekKey(r.Context(), u.ID); err != nil {
					return err
				}
			}
			a.credentials.removeKind(s.hash, kind)
			return nil
		}); err != nil {
			a.credentialChangeError(w, r, u, err)
			return
		}
		http.Redirect(w, r, credentialReturn(r), http.StatusSeeOther)
	}
}
