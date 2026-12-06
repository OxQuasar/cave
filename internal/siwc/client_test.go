package siwc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fixtureRedirect  = "http://127.0.0.1:1455/auth/callback?stage=a%2Bb"
	fixtureClientID  = "oaiapp_fixture"
	fixtureCode      = "fixture-code+=&%/"
	fixtureAccess    = "fixture-access.token"
	fixtureRefresh   = "fixture-refresh-token"
	fixtureScopes    = "chatgpt.tokens.use.direct email offline_access openid profile resource.invoke"
	fixtureKeyID     = "fixture-key"
	fixtureIssuer    = "https://auth.openai.com"
	fixtureAuthURL   = "https://auth.openai.com/api/accounts/authorize"
	fixtureTokenURL  = "https://auth.openai.com/api/accounts/oauth/token"
	fixtureJWKSURL   = "https://auth.openai.com/.well-known/jwks.json"
	fixtureModelsURL = "https://api.openai.com/v1/models"
	fixtureResource  = "https://api.openai.com/v1"
	listed62         = `{"slug":"gpt-6.2-sol","display_name":"GPT-6.2","visibility":"list"}`
	listed61         = `{"slug":"gpt-6.1-sol","display_name":"GPT-6.1","visibility":"list"}`
	hidden62         = `{"slug":"gpt-6.2-sol","visibility":"hidden"}`
	unknownModel     = `{"slug":"gpt-6.3-sol","visibility":"list"}`
)

var (
	fixtureAttempt = Attempt{State: "fixture-state", Nonce: "fixture-nonce", Verifier: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"}
	fixtureTime    = time.Unix(1796508000, 123).UTC()
	generateKey    = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })
)

func TestAuthorize(t *testing.T) {
	const hostID = "urn:uuid:53f94610-946c-42b3-b673-790a846551c9"
	address := (Client{}).Authorize(fixtureRedirect, hostID, fixtureAttempt)
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := strings.Cut(address, "?"); got != fixtureAuthURL || u.Fragment != "" {
		t.Fatalf("wrong authorization endpoint: %s", address)
	}
	want := url.Values{
		"client_id":             {"dynamic_agent_client"},
		"agent_name_hint":       {"Cave"},
		"ext_agent_host_id":     {hostID},
		"response_type":         {"code"},
		"redirect_uri":          {fixtureRedirect},
		"scope":                 {"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"},
		"resource":              {fixtureResource},
		"state":                 {fixtureAttempt.State},
		"nonce":                 {fixtureAttempt.Nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, // RFC 7636 example
	}
	if !reflect.DeepEqual(u.Query(), want) {
		t.Fatalf("authorization query = %v; want %v", u.Query(), want)
	}
	for _, redirect := range []string{
		"", "http://localhost:1455/auth/callback", "http://[::1]:1455/auth/callback",
		"http://127.0.0.1.evil.test/auth/callback", "https://127.0.0.1/auth/callback",
		"http://user@127.0.0.1/auth/callback", "http://127.0.0.1:0/auth/callback",
		"http://127.0.0.1:65536/auth/callback", "http://127.0.0.1:80", "http://127.0.0.1/callback#",
	} {
		if (Client{}).Authorize(redirect, hostID, fixtureAttempt) != "" {
			t.Errorf("accepted redirect %q", redirect)
		}
	}
	if (Client{}).Authorize(fixtureRedirect, "", fixtureAttempt) != "" ||
		(Client{}).Authorize(fixtureRedirect, hostID, Attempt{Nonce: fixtureAttempt.Nonce, Verifier: fixtureAttempt.Verifier}) != "" {
		t.Error("accepted missing host ID or state")
	}
}

func TestNewAttempt(t *testing.T) {
	seen := make(map[string]bool)
	for range 32 {
		a := NewAttempt()
		for _, s := range []string{a.State, a.Nonce, a.Verifier} {
			decoded, err := base64.RawURLEncoding.Strict().DecodeString(s)
			if err != nil || len(decoded) != 32 || seen[s] {
				t.Fatal("attempt values must be fresh 256-bit base64url values")
			}
			seen[s] = true
		}
	}
}

func TestExchangeSelectsVisibleDocumentedModel(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"prefer 6.2 regardless of order", catalog(listed61, unknownModel, listed62), "gpt-6.2-sol"},
		{"fallback when 6.2 is hidden", catalog(hidden62, listed61), "gpt-6.1-sol"},
		{"case variants cannot override visibility", catalog(`{"slug":"gpt-6.2-sol","visibility":"hidden","Visibility":"list"}`, listed61), "gpt-6.1-sol"},
		{"fallback when 6.2 is absent", catalog(listed61, unknownModel), "gpt-6.1-sol"},
		{"fail closed", catalog(hidden62, unknownModel, `{"slug":"gpt-6.1-sol"}`), ""},
		{"not a platform API data array", `{"data":[{"id":"gpt-6.2-sol"}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := makeClient(t, tokenFixture(t, nil), keyFixture(t, nil), tc.body)
			got, err := runExchange(c)
			if tc.want == "" {
				requireFailure(t, got, err, "no supported model")
				return
			}
			want := Grant{Token: fixtureAccess, Model: tc.want, Expires: fixtureTime.Add(time.Hour)}
			if err != nil || got != want {
				t.Fatalf("grant match = %v; error = %v", got == want, err)
			}
		})
	}
}

func TestExchangeRejectsInvalidCallbackInput(t *testing.T) {
	c := makeClient(t) // no request should reach the transport
	for _, tc := range []struct {
		redirect, clientID, code string
		attempt                  Attempt
	}{
		{fixtureRedirect, "", fixtureCode, fixtureAttempt},
		{fixtureRedirect, "dynamic_agent_client", fixtureCode, fixtureAttempt},
		{fixtureRedirect, "client&secret=x", fixtureCode, fixtureAttempt},
		{fixtureRedirect, fixtureClientID, "", fixtureAttempt},
		{fixtureRedirect, fixtureClientID, strings.Repeat("x", 4097), fixtureAttempt},
		{fixtureRedirect, fixtureClientID, fixtureCode, Attempt{Nonce: fixtureAttempt.Nonce, Verifier: "too-short"}},
		{fixtureRedirect, fixtureClientID, fixtureCode, Attempt{Verifier: fixtureAttempt.Verifier}},
		{"https://example.test/auth/callback", fixtureClientID, fixtureCode, fixtureAttempt},
	} {
		g, err := c.Exchange(context.Background(), tc.redirect, tc.clientID, tc.code, tc.attempt)
		requireFailure(t, g, err, "invalid ChatGPT registration callback")
	}
}

func TestExchangeRejectsBadTokenResponses(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
		message     string
	}{
		{"missing invoke", "scope", "chatgpt.tokens.use.direct", "permission"},
		{"missing direct", "scope", "resource.invoke", "permission"},
		{"prefixed scope", "scope", "resource.invoke xchatgpt.tokens.use.direct", "permission"},
		{"suffixed scope", "scope", "resource.invoke chatgpt.tokens.use.direct.foo", "permission"},
		{"case mismatch", "scope", "RESOURCE.INVOKE chatgpt.tokens.use.direct", "permission"},
		{"wrong separator", "scope", "resource.invoke\tchatgpt.tokens.use.direct", "permission"},
		{"missing bearer", "token_type", nil, "access token response"},
		{"wrong type", "token_type", "Basic", "access token response"},
		{"header injection", "access_token", "fixture-access.token\r\nOther: bad", "access token response"},
		{"oversized token", "access_token", strings.Repeat("x", 16385), "access token response"},
		{"expired access", "expires_in", 0, "access token response"},
		{"absurd lifetime", "expires_in", int64(9223372036854775807), "access token response"},
		{"missing identity", "id_token", nil, "invalid ChatGPT ID token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tokenFixture(t, func(m map[string]any) { m[tc.field] = tc.value })
			g, err := runExchange(makeClient(t, body))
			requireFailure(t, g, err, tc.message)
		})
	}
	for _, name := range []string{"Scope", "scope"} {
		body := tokenFixture(t, func(m map[string]any) { m["scope"] = "resource.invoke" })
		body = strings.TrimSuffix(body, "}") + `,"` + name + `":"` + fixtureScopes + `"}`
		g, err := runExchange(makeClient(t, body))
		want := "permission"
		if name == "scope" {
			want = "invalid ChatGPT token exchange response"
		}
		requireFailure(t, g, err, want)
	}
}

func TestExchangeBoundsAndSafeErrors(t *testing.T) {
	tokenBody, keysBody := tokenFixture(t, nil), keyFixture(t, nil)
	for _, tc := range []struct {
		name, message string
		bodies        []string
	}{
		{"token response too large", "invalid ChatGPT token exchange response", []string{tokenBody + strings.Repeat(" ", 64<<10)}},
		{"key response too large", "invalid ChatGPT signing keys response", []string{tokenBody, keysBody + strings.Repeat(" ", 256<<10)}},
		{"catalog too large", "invalid ChatGPT model catalog response", []string{tokenBody, keysBody, catalog(listed62) + strings.Repeat(" ", 1<<20)}},
		{"trailing garbage", "invalid ChatGPT token exchange response", []string{tokenBody + fixtureRefresh}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := runExchange(makeClient(t, tc.bodies...))
			requireFailure(t, g, err, tc.message)
		})
	}
	for _, status := range []int{302, 307, 400} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			c := Client{transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != fixtureTokenURL {
					t.Fatal("followed an upstream redirect")
				}
				resp := response(status, fixtureRefresh)
				resp.Header.Set("Location", "https://auth.openai.com/elsewhere?code="+fixtureRefresh)
				return resp, nil
			})}
			g, err := runExchange(c)
			requireFailure(t, g, err, "token exchange failed (HTTP")
			if calls != 1 {
				t.Fatalf("requests = %d; want one", calls)
			}
		})
	}
	c := Client{transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(fixtureRefresh)
	})}
	g, err := runExchange(c)
	requireFailure(t, g, err, "token exchange request failed")
}

func TestExchangeDoesNotSendBearerToRedirect(t *testing.T) {
	tokens, keys := tokenFixture(t, nil), keyFixture(t, nil)
	c := makeClient(t, tokens, keys, "")
	original := c.transport
	c.transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := original.RoundTrip(r)
		if r.URL.String() == fixtureModelsURL {
			resp.StatusCode = http.StatusTemporaryRedirect
			resp.Header.Set("Location", "https://api.openai.com/other")
		}
		return resp, err
	})
	g, err := runExchange(c)
	requireFailure(t, g, err, "model catalog failed (HTTP 307)")
}

func TestExchangeUsesConservativeExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, delayedURL string
		delay            time.Duration
		valid, catalog   bool
	}{
		{"token response delay", fixtureTokenURL, time.Second, true, true},
		{"expires before catalog", fixtureTokenURL, 2 * time.Second, false, false},
		{"expires during catalog", fixtureModelsURL, 2 * time.Second, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := []string{tokenFixture(t, func(m map[string]any) { m["expires_in"] = 2 }), keyFixture(t, nil)}
			if tc.catalog {
				bodies = append(bodies, catalog(listed62))
			}
			c := makeClient(t, bodies...)
			now := fixtureTime
			c.now = func() time.Time { return now }
			original := c.transport
			c.transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == tc.delayedURL {
					now = now.Add(tc.delay)
				}
				return original.RoundTrip(r)
			})
			g, err := runExchange(c)
			if !tc.valid {
				requireFailure(t, g, err, "expired during sign-in")
			} else if err != nil || g.Expires != fixtureTime.Add(2*time.Second) {
				t.Fatalf("wrong grant expiry: %v, error %v", g.Expires, err)
			}
		})
	}
}

func TestExchangePropagatesCancellationWhileReadingBody(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := Client{transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		resp := response(http.StatusOK, "")
		resp.Body = io.NopCloser(readFunc(func([]byte) (int, error) {
			cancel()
			return 0, r.Context().Err()
		}))
		return resp, nil
	})}
	g, err := c.Exchange(ctx, fixtureRedirect, fixtureClientID, fixtureCode, fixtureAttempt)
	if g != (Grant{}) || !errors.Is(err, context.Canceled) {
		t.Fatalf("did not propagate cancellation: %v", err)
	}
}

func catalog(models ...string) string { return `{"models":[` + strings.Join(models, ",") + `]}` }

func runExchange(c Client) (Grant, error) {
	return c.Exchange(context.Background(), fixtureRedirect, fixtureClientID, fixtureCode, fixtureAttempt)
}

func requireFailure(t *testing.T, g Grant, err error, want string) {
	t.Helper()
	if g != (Grant{}) || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected zero grant and error containing %q, got error %v", want, err)
	}
	for _, secret := range []string{fixtureCode, fixtureAccess, fixtureRefresh, fixtureAttempt.Verifier, fixtureAttempt.Nonce, fixtureClientID} {
		if strings.Contains(err.Error(), secret) {
			t.Fatal("credential or attempt value leaked into error")
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type readFunc func([]byte) (int, error)

func (f readFunc) Read(b []byte) (int, error) { return f(b) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

// Supply replies in wire order. Unexpected additional requests hit this
// fixture, never the network. Assert the exact destination and credentials.
func makeClient(t *testing.T, bodies ...string) Client {
	t.Helper()
	calls := 0
	t.Cleanup(func() {
		if calls != len(bodies) {
			t.Errorf("requests = %d; want %d", calls, len(bodies))
		}
	})
	return Client{now: func() time.Time { return fixtureTime }, transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		i := calls
		calls++
		if i >= len(bodies) {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		wantURL := []string{fixtureTokenURL, fixtureJWKSURL, fixtureModelsURL}[i]
		if r.URL.String() != wantURL {
			t.Fatalf("request URL = %s; want %s", r.URL, wantURL)
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 15*time.Second {
			t.Fatal("request missing exchange deadline")
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("Cookie") != "" {
			t.Fatal("unexpected accept or cookie header")
		}
		wantAuth := ""
		if i == 2 {
			wantAuth = "Bearer " + fixtureAccess
		}
		if r.Header.Get("Authorization") != wantAuth {
			t.Fatal("wrong credential at upstream endpoint")
		}
		if i == 0 {
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Fatal("wrong token exchange method or content type")
			}
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			want := url.Values{
				"grant_type": {"authorization_code"}, "client_id": {fixtureClientID},
				"code": {fixtureCode}, "code_verifier": {fixtureAttempt.Verifier},
				"redirect_uri": {fixtureRedirect}, "resource": {fixtureResource},
			}
			if !reflect.DeepEqual(r.PostForm, want) {
				t.Fatal("token exchange form did not match public client grant")
			}
			if err := r.Body.Close(); err != nil {
				t.Fatal(err)
			}
		} else if r.Method != http.MethodGet || r.Body != nil {
			t.Fatal("key and catalog requests must use GET without a body")
		}
		return response(http.StatusOK, bodies[i]), nil
	})}
}

func key(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func keyFixture(t *testing.T, modify func(map[string]any)) string {
	jwk := map[string]any{
		"kid": fixtureKeyID, "kty": "RSA", "alg": "RS256", "use": "sig", "key_ops": []string{"verify"},
		"n": b64(key(t).N.Bytes()), "e": b64(big.NewInt(int64(key(t).E)).Bytes()),
	}
	if modify != nil {
		modify(jwk)
	}
	return `{"keys":[{"kid":"old-key","kty":"EC"},` + jsonFixture(t, jwk) + `]}`
}

func tokenFixture(t *testing.T, modify func(map[string]any)) string {
	t.Helper()
	m := map[string]any{
		"access_token": fixtureAccess, "token_type": "Bearer", "expires_in": 3600, "scope": fixtureScopes,
		"refresh_token": fixtureRefresh, "earliest_refresh_at": fixtureTime.Unix(),
	}
	if modify != nil {
		modify(m)
	}
	if _, present := m["id_token"]; !present {
		m["id_token"] = sign(t, `{"alg":"RS256","kid":"fixture-key"}`, jsonFixture(t, claimsFixture()))
	}
	return jsonFixture(t, m)
}

func claimsFixture() map[string]any {
	return map[string]any{
		"iss": fixtureIssuer, "aud": []string{fixtureClientID}, "sub": "subject-1", "nonce": fixtureAttempt.Nonce,
		"iat": fixtureTime.Unix() - 1, "exp": fixtureTime.Unix() + 3600,
	}
}

func jsonFixture(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(t *testing.T, header, payload string) string {
	t.Helper()
	input := b64([]byte(header)) + "." + b64([]byte(payload))
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key(t), crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64(sig)
}
