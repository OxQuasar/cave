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
	maxOpenAIKeys       = 1024
	defaultChatProvider = "default"
	openAIAPIKey        = "OpenAI API key"
	chatGPTPlan         = "ChatGPT plan"
	chatGPTPlanExpired  = "ChatGPT plan expired"
)

// Accept project and legacy API keys, not OAuth tokens or arbitrary headers.
// Saving checks syntax only; OpenAI authenticates the first chat request.
var openAIKeyPattern = regexp.MustCompile(`^sk-[A-Za-z0-9_-]+$`)

// openAIKeys belongs to one app process. Credentials are never part of a user
// record, transcript, preview, or cookie. Each Cave session has one entry.
type openAIKeys struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*openAIKey
}

type openAICredential struct {
	value   string
	model   string    // Non-empty only for a ChatGPT plan.
	expires time.Time // Optional provider lifetime, independent of the Cave session.
}

type openAIKey struct {
	openAICredential
	version string // Non-secret selection version, independent of credential material.
	timer   *time.Timer
	purge   *time.Timer
}

func (c openAICredential) kind() string {
	if c.model != "" {
		if c.value == "" {
			return chatGPTPlanExpired
		}
		return chatGPTPlan
	}
	if c.value != "" {
		return openAIAPIKey
	}
	return ""
}

// openAIRun resolves the same key before every model turn. Revoking it does
// not undo an already-started request, but it prevents later paid tool turns.
type openAIRun struct {
	keys         *openAIKeys
	session      sessionInfo
	selection    string
	newProvider  func(string) ai.Provider
	planProvider func(string, string) ai.Provider
}

func (p openAIRun) Turn(ctx context.Context, history []ai.Message, onText func(string) error) (ai.Turn, error) {
	c, selection := p.keys.get(p.session)
	if c.value == "" || selection != p.selection {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	if c.model != "" {
		return p.planProvider(c.value, c.model).Turn(ctx, history, onText)
	}
	return p.newProvider(c.value).Turn(ctx, history, onText)
}

func (k *openAIKeys) get(s sessionInfo) (openAICredential, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now().UTC()
	if s.expires.After(now) {
		if e := k.entries[s.hash]; e != nil {
			if !e.expires.IsZero() && !e.expires.After(now) {
				e.value = ""
			}
			return e.openAICredential, e.version
		}
	}
	return openAICredential{}, defaultChatProvider
}

func (k *openAIKeys) save(s sessionInfo, c openAICredential) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now().UTC()
	if !s.expires.After(now) || (!c.expires.IsZero() && !c.expires.After(now)) {
		return false
	}
	prev := k.entries[s.hash]
	if prev == nil && len(k.entries) >= maxOpenAIKeys {
		return false
	}
	k.delete(s.hash)
	if k.entries == nil {
		k.entries = make(map[[sha256.Size]byte]*openAIKey)
	}
	e := &openAIKey{openAICredential: c, version: rand.Text()}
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
	return true
}

func (k *openAIKeys) remove(hash [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.delete(hash)
}

func (k *openAIKeys) removeKind(hash [sha256.Size]byte, plan bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if e := k.entries[hash]; e != nil && (e.model != "") == plan {
		k.delete(hash)
		return true
	}
	return false
}

// delete requires mu.
func (k *openAIKeys) delete(hash [sha256.Size]byte) {
	if e := k.entries[hash]; e != nil {
		e.timer.Stop()
		if e.purge != nil {
			e.purge.Stop()
		}
		e.value = ""
		delete(k.entries, hash)
	}
}

func (a *app) saveOpenAIKey(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, http.StatusBadRequest, u, "Invalid API key form.", personalPath)
		return
	}
	values := r.PostForm["api_key"]
	if len(values) != 1 {
		a.problem(w, http.StatusBadRequest, u, "Enter an OpenAI API key from the API dashboard.", personalPath)
		return
	}
	key := strings.TrimSpace(values[0])
	if len(key) > 512 || !openAIKeyPattern.MatchString(key) || strings.HasPrefix(key, "sk-admin-") {
		a.problem(w, http.StatusBadRequest, u, "Enter an OpenAI API key from the API dashboard, not an organization admin key or a ChatGPT sign-in token.", personalPath)
		return
	}
	saved, err := a.setOpenAIKey(r.Context(), requestSession(r), key)
	if errors.Is(err, store.ErrNotFound) {
		a.problem(w, http.StatusUnauthorized, u, "Sign in again to set an API key.", "/login")
		return
	}
	if err != nil {
		a.fail(w, r, u, err, personalPath)
		return
	}
	if !saved {
		a.problem(w, http.StatusServiceUnavailable, u, "Cave could not set the key for this session. Sign in again or try later.", personalPath)
		return
	}
	http.Redirect(w, r, personalPath+"#ai-settings", http.StatusSeeOther)
}

// Parse the body before locking. Recheck the session under the same lock
// that revokes it so a delayed form submission cannot reinsert a signed-out key.
func (a *app) setOpenAIKey(ctx context.Context, s sessionInfo, key string) (bool, error) {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	if _, _, err := a.store.SessionUser(ctx, s.hash[:], time.Now().UTC()); err != nil {
		return false, err
	}
	if !a.openAIKeys.save(s, openAICredential{value: key}) {
		return false, nil
	}
	a.cancelChatGPT(s.hash)
	return true, nil
}

func (a *app) removeOpenAIKey(w http.ResponseWriter, r *http.Request, _ store.User) {
	hash := requestSession(r).hash
	a.keyChanges.Lock()
	if a.openAIKeys.removeKind(hash, false) {
		a.cancelChatGPT(hash)
	}
	a.keyChanges.Unlock()
	http.Redirect(w, r, aiSettings, http.StatusSeeOther)
}
