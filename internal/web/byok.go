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
)

// Accept project and legacy API keys, not OAuth tokens or arbitrary headers.
// Saving checks syntax only; OpenAI authenticates the first chat request.
var openAIKeyPattern = regexp.MustCompile(`^sk-[A-Za-z0-9_-]+$`)

// openAIKeys belongs to one app process. It is never part of a user record,
// transcript, preview, or cookie. Expiry uses the authenticated DB session.
type openAIKeys struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*openAIKey
}

type openAIKey struct {
	value string
	// Non-secret selection version. Never derive it from key material.
	version string
	timer   *time.Timer
}

// openAIRun resolves the same key before every model turn. Revoking it does
// not undo an already-started request, but it prevents later paid tool turns.
type openAIRun struct {
	keys        *openAIKeys
	session     sessionInfo
	selection   string
	newProvider func(string) ai.Provider
}

func (p openAIRun) Turn(ctx context.Context, history []ai.Message, onText func(string) error) (ai.Turn, error) {
	key, selection := p.keys.get(p.session)
	if key == "" || selection != p.selection {
		return ai.Turn{}, ai.ErrCredentialChanged
	}
	return p.newProvider(key).Turn(ctx, history, onText)
}

func (k *openAIKeys) get(s sessionInfo) (key, selection string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s.expires.After(time.Now().UTC()) {
		if e := k.entries[s.hash]; e != nil {
			return e.value, e.version
		}
	}
	return "", defaultChatProvider
}

func (k *openAIKeys) save(s sessionInfo, key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !s.expires.After(time.Now().UTC()) {
		return false
	}
	prev := k.entries[s.hash]
	if prev == nil && len(k.entries) >= maxOpenAIKeys {
		return false
	}
	if prev != nil {
		prev.timer.Stop()
	}
	if k.entries == nil {
		k.entries = make(map[[sha256.Size]byte]*openAIKey)
	}
	e := &openAIKey{value: key, version: rand.Text()}
	// Lock before starting the timer, so even an immediate expiry sees e.
	e.timer = time.AfterFunc(time.Until(s.expires), func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.entries[s.hash] == e {
			delete(k.entries, s.hash)
		}
	})
	k.entries[s.hash] = e
	return true
}

func (k *openAIKeys) remove(hash [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if e := k.entries[hash]; e != nil {
		e.timer.Stop()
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
	return a.openAIKeys.save(s, key), nil
}

func (a *app) removeOpenAIKey(w http.ResponseWriter, r *http.Request, _ store.User) {
	a.openAIKeys.remove(requestSession(r).hash)
	http.Redirect(w, r, personalPath+"#ai-settings", http.StatusSeeOther)
}
