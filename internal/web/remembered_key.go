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

// RememberedKeyCipher encrypts personal AI credentials before they reach PostgreSQL.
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

func rememberedKeyAAD(userID string, kind credentialKind) []byte {
	if kind == deepSeekKey {
		// DeepSeek credentials already use this format in deployed databases.
		return []byte("cave:remembered-deepseek:v1:" + userID)
	}
	return []byte("cave:remembered:" + string(kind) + ":v1:" + userID)
}

func (c *RememberedKeyCipher) seal(userID string, kind credentialKind, key string) []byte {
	plaintext := []byte(key)
	defer clear(plaintext)
	return c.aead.Seal(nil, nil, plaintext, rememberedKeyAAD(userID, kind))
}

func (c *RememberedKeyCipher) open(userID string, kind credentialKind, ciphertext []byte) (string, error) {
	if c == nil {
		return "", ai.ErrCredentialUnreadable
	}
	plaintext, err := c.aead.Open(nil, nil, ciphertext, rememberedKeyAAD(userID, kind))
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
	info, err := a.store.RememberedCredential(ctx, u.ID)
	if err != nil || info.Version == "" {
		return c, selection, err
	}
	return aiCredential{kind: credentialKind(info.Kind), expires: info.ExpiresAt, remembered: true}, rememberedSelectionPrefix + info.Version, nil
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
	kind, ciphertext, err := a.store.RememberedCiphertext(ctx, userID, version, s.hash[:], time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) {
		return aiCredential{}, "", ai.ErrCredentialChanged
	}
	if err != nil {
		return aiCredential{}, "", err
	}
	key, err := a.config.RememberedKeys.open(userID, credentialKind(kind), ciphertext)
	if err != nil {
		return aiCredential{}, "", err
	}
	c = aiCredential{kind: credentialKind(kind), value: key, remembered: true}
	if c.kind == codexToken {
		var ok bool
		c, ok = parseCodexToken(key, time.Now().UTC())
		if !ok {
			return aiCredential{}, "", ai.ErrCredentialChanged
		}
		c.remembered = true
	}
	return c, selection, nil
}
