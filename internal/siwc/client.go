// Package siwc implements first-time Sign in with ChatGPT for OpenAI's
// open-source ChatGPT plan flow. It does not retain or refresh credentials.
package siwc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	issuer        = "https://auth.openai.com"
	authorizeURL  = issuer + "/api/accounts/authorize"
	tokenURL      = issuer + "/api/accounts/oauth/token"
	jwksURL       = issuer + "/.well-known/jwks.json"
	resource      = "https://api.openai.com/v1"
	modelsURL     = resource + "/models"
	dynamicClient = "dynamic_agent_client"
	invokeScope   = "resource.invoke"
	directScope   = "chatgpt.tokens.use.direct"
	requestScopes = "openid profile email offline_access " + invokeScope + " " + directScope

	exchangeTimeout  = 15 * time.Second
	maxAccessSeconds = 3600 // documented lifetime, in seconds
	maxTokenBody     = 64 << 10
	maxJWKSBody      = 256 << 10
	maxModelsBody    = 1 << 20
	maxToken         = 16 << 10
)

// Client's zero value uses the fixed production endpoints.
type Client struct {
	transport http.RoundTripper
	now       func() time.Time
}

// Attempt holds the browser transaction secrets. Bind it and the exact
// redirect URI to the initiating session, expire it, and consume it only once.
type Attempt struct{ State, Nonce, Verifier string }

// Grant is a session-only bearer credential. Do not log or persist it.
type Grant struct {
	Token   string
	Expires time.Time
	Model   string
}

// NewAttempt generates independent 256-bit state, nonce, and PKCE values.
func NewAttempt() Attempt {
	randomValue := func() string {
		var bytes [32]byte
		rand.Read(bytes[:])
		return base64.RawURLEncoding.EncodeToString(bytes[:])
	}
	return Attempt{State: randomValue(), Nonce: randomValue(), Verifier: randomValue()}
}

// Authorize returns the browser URL for initial dynamic registration, or ""
// for invalid input. The caller provides a stable, opaque host ID and starts
// the listener for the HTTP 127.0.0.1 redirect before opening the URL.
func (c Client) Authorize(redirect, hostID string, a Attempt) string {
	if !validRedirect(redirect) || !visibleASCII(hostID, 512) || !unreserved(a.State, 1, 128) || !validAttempt(a) {
		return ""
	}
	challenge := sha256.Sum256([]byte(a.Verifier))
	return authorizeURL + "?" + url.Values{
		"client_id":             {dynamicClient},
		"agent_name_hint":       {"Cave"},
		"ext_agent_host_id":     {hostID},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"scope":                 {requestScopes},
		"resource":              {resource},
		"state":                 {a.State},
		"nonce":                 {a.Nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}.Encode()
}

// Exchange uses the issued client ID from the registration callback. Before
// calling, validate the returned state, handle any OAuth error, and consume
// the pending attempt. Pass the exact redirect used in Authorize.
func (c Client) Exchange(ctx context.Context, redirect, clientID, code string, a Attempt) (Grant, error) {
	if !validRedirect(redirect) || !unreserved(clientID, 1, 256) || clientID == dynamicClient ||
		!visibleASCII(code, 4096) || !validAttempt(a) {
		return Grant{}, errors.New("invalid ChatGPT registration callback")
	}

	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {a.Verifier},
		"redirect_uri":  {redirect},
		"resource":      {resource},
	}
	// Start the lifetime conservatively: a delayed response must not move
	// the local expiry beyond the lifetime measured by the provider.
	startedAt := c.clock()
	tokens, err := c.requestObject(ctx, "token exchange", http.MethodPost, tokenURL, form.Encode(), "", maxTokenBody)
	if err != nil {
		return Grant{}, err
	}
	accessToken, expiresIn := tokens.text("access_token"), tokens.integer("expires_in")
	if !strings.EqualFold(tokens.text("token_type"), "Bearer") || !validBearer(accessToken) ||
		expiresIn <= 0 || expiresIn > maxAccessSeconds {
		return Grant{}, errors.New("invalid ChatGPT access token response")
	}
	// Scope entries are exact, case-sensitive OAuth tokens separated by spaces.
	scopes := " " + tokens.text("scope") + " "
	if !strings.Contains(scopes, " "+invokeScope+" ") || !strings.Contains(scopes, " "+directScope+" ") {
		return Grant{}, errors.New("ChatGPT plan permission was not granted")
	}
	if err := c.verifyIDToken(ctx, tokens.text("id_token"), clientID, a.Nonce, accessToken); err != nil {
		return Grant{}, err
	}
	expires := startedAt.Add(time.Duration(expiresIn) * time.Second)
	expired := errors.New("ChatGPT access token expired during sign-in")
	if !c.clock().Before(expires) {
		return Grant{}, expired
	}
	model, err := c.eligibleModel(ctx, accessToken)
	if err != nil {
		return Grant{}, err
	}
	if !c.clock().Before(expires) {
		return Grant{}, expired
	}
	return Grant{Token: accessToken, Expires: expires, Model: model}, nil
}

func (c Client) eligibleModel(ctx context.Context, token string) (string, error) {
	catalog, err := c.requestObject(ctx, "model catalog", http.MethodGet, modelsURL, "", token, maxModelsBody)
	if err != nil {
		return "", err
	}
	var models []json.RawMessage
	if raw := catalog["models"]; raw != nil && json.Unmarshal(raw, &models) != nil {
		return "", errors.New("invalid ChatGPT model catalog response")
	}
	// Use only visible slugs documented for this plan flow's Responses API.
	preferred, fallback := false, false
	for _, raw := range models {
		model := parseObject(raw)
		if model == nil {
			return "", errors.New("invalid ChatGPT model catalog response")
		}
		if model.text("visibility") != "list" {
			continue
		}
		switch model.text("slug") {
		case "gpt-6.2-sol":
			preferred = true
		case "gpt-6.1-sol":
			fallback = true
		}
	}
	if preferred {
		return "gpt-6.2-sol", nil
	}
	if fallback {
		return "gpt-6.1-sol", nil
	}
	return "", errors.New("no supported model in the ChatGPT plan catalog")
}

var productionTransport = &http.Transport{
	ForceAttemptHTTP2:      true,
	MaxIdleConns:           8,
	IdleConnTimeout:        90 * time.Second,
	MaxResponseHeaderBytes: 64 << 10,
}

func (c Client) requestObject(ctx context.Context, stage, method, endpoint, form, bearer string, limit int64) (object, error) {
	transport := c.transport
	if transport == nil {
		transport = productionTransport
	}
	client := http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var bodyReader io.Reader
	if form != "" {
		bodyReader = strings.NewReader(form)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("ChatGPT %s request could not be built", stage)
	}
	req.Header.Set("Accept", "application/json")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	failed := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("ChatGPT %s failed: %w", stage, err)
		}
		// Neither transport/decoder errors nor provider bodies are safe to echo.
		return fmt.Errorf("ChatGPT %s request failed", stage)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, failed()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ChatGPT %s failed (HTTP %d)", stage, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || ctx.Err() != nil {
		return nil, failed()
	}
	if int64(len(body)) <= limit {
		if obj := parseObject(body); obj != nil {
			return obj, nil
		}
	}
	return nil, fmt.Errorf("invalid ChatGPT %s response", stage)
}

func (c Client) clock() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func validRedirect(raw string) bool {
	if len(raw) > 2048 || strings.Contains(raw, "#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Path == "" {
		return false
	}
	if u.Host == "127.0.0.1" {
		return true
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port != 0 && u.Host == "127.0.0.1:"+u.Port()
}

func validAttempt(a Attempt) bool {
	return unreserved(a.Nonce, 1, 128) && unreserved(a.Verifier, 43, 128)
}

func unreserved(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := range len(s) {
		ch := s[i]
		if !alphaNumeric(ch) && !strings.ContainsRune("-._~", rune(ch)) {
			return false
		}
	}
	return true
}

func visibleASCII(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}

func validBearer(token string) bool {
	if len(token) == 0 || len(token) > maxToken {
		return false
	}
	value := strings.TrimRight(token, "=")
	if value == "" {
		return false
	}
	for i := range len(value) {
		ch := value[i]
		if !alphaNumeric(ch) && !strings.ContainsRune("-._~+/", rune(ch)) {
			return false
		}
	}
	return true
}

func alphaNumeric(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
}
