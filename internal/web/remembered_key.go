package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

const rememberedSelectionPrefix = "remembered:"

// RememberedKeyCipher encrypts API keys before they reach PostgreSQL.
type RememberedKeyCipher struct{ aead cipher.AEAD }

// NewRememberedKeyCipher takes a separately configured, hex-encoded AES-256
// key. An empty value disables remembering new keys.
func NewRememberedKeyCipher(value string) (*RememberedKeyCipher, error) {
	if value == "" {
		return nil, nil
	}
	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("CAVE_REMEMBERED_KEY_SECRET must be a hex-encoded 32-byte key")
	}
	block, err := aes.NewCipher(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &RememberedKeyCipher{aead}, nil
}

func rememberedKeyAAD(userID string) []byte { return []byte("cave:remembered-deepseek:v1:" + userID) }

func (c *RememberedKeyCipher) seal(userID, key string) []byte {
	plaintext := []byte(key)
	defer clear(plaintext)
	return c.aead.Seal(nil, nil, plaintext, rememberedKeyAAD(userID))
}

func (c *RememberedKeyCipher) open(userID string, ciphertext []byte) (string, error) {
	if c == nil {
		return "", ai.ErrCredentialUnreadable
	}
	plaintext, err := c.aead.Open(nil, nil, ciphertext, rememberedKeyAAD(userID))
	if err != nil {
		return "", ai.ErrCredentialUnreadable
	}
	defer clear(plaintext)
	return string(plaintext), nil
}

func (a *app) ownChatSelection(ctx context.Context, s sessionInfo, u store.User) (aiCredential, string, error) {
	c, selection := a.credentials.get(s)
	if selection != defaultChatProvider || !u.Approved || !s.expires.After(time.Now().UTC()) {
		return c, selection, nil
	}
	version, err := a.store.RememberedDeepSeekVersion(ctx, u.ID)
	if err != nil || version == "" {
		return c, selection, err
	}
	return aiCredential{kind: deepSeekKey, remembered: true}, rememberedSelectionPrefix + version, nil
}

// turnCredential checks that the run's credential still applies before handing
// it to the upstream provider. No DB key is decrypted just to render a page.
func (a *app) turnCredential(ctx context.Context, s sessionInfo, userID, selection string) (aiCredential, string, error) {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	c, current := a.credentials.get(s)
	version, remembered := strings.CutPrefix(selection, rememberedSelectionPrefix)
	if !remembered || current != defaultChatProvider {
		return c, current, nil
	}
	ciphertext, err := a.store.RememberedDeepSeekKey(ctx, userID, version, s.hash[:], time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) {
		return aiCredential{}, "", ai.ErrCredentialChanged
	}
	if err != nil {
		return aiCredential{}, "", err
	}
	key, err := a.config.RememberedKeys.open(userID, ciphertext)
	return aiCredential{kind: deepSeekKey, value: key, remembered: true}, selection, err
}
