package siwc

import (
	"crypto/sha256"
	"strings"
	"testing"
)

const fixtureHeader = `{"alg":"RS256","kid":"fixture-key"}`

func TestExchangeVerifiesClaimsBeforeCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, claim string
		value       any
	}{
		{"issuer", "iss", "https://auth.openai.com/"},
		{"audience", "aud", "dynamic_agent_client"},
		{"wrong array audience", "aud", []string{"oaiapp_other"}},
		{"multiple audiences", "aud", []string{fixtureClientID, "oaiapp_other"}},
		{"authorized party", "azp", "oaiapp_other"},
		{"nonce mismatch", "nonce", "other-nonce"},
		{"expiration boundary", "exp", fixtureTime.Unix()},
		{"missing expiration", "exp", nil},
		{"expiration is not a number", "exp", "1796511600"},
		{"future issued-at", "iat", fixtureTime.Unix() + 20},
		{"missing issued-at", "iat", nil},
		{"future not-before", "nbf", fixtureTime.Unix() + 20},
		{"missing subject", "sub", nil},
		{"blank subject", "sub", "\t "},
		{"nonstring subject", "sub", 5},
		{"malformed session ID", "sid", " "},
		{"wrong access token hash", "at_hash", "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := claimsFixture()
			if tc.value == nil {
				delete(claims, tc.claim)
			} else {
				claims[tc.claim] = tc.value
			}
			raw := sign(t, fixtureHeader, jsonFixture(t, claims))
			g, err := runExchange(makeClient(t, withIDToken(t, raw), keyFixture(t, nil)))
			requireFailure(t, g, err, "invalid ChatGPT ID token")
		})
	}
}

func TestExchangeAcceptsBoundAccessTokenAndUsesOnlyFixedJWKS(t *testing.T) {
	claims := claimsFixture()
	claims["aud"] = fixtureClientID
	claims["azp"] = fixtureClientID
	claims["nbf"] = fixtureTime.Unix() - 1
	claims["sid"] = "fixture-session"
	digest := sha256.Sum256([]byte(fixtureAccess))
	claims["at_hash"] = b64(digest[:16])
	raw := sign(t, `{"alg":"RS256","kid":"fixture-key","jku":"https://fixture.invalid/keys","x5u":"https://fixture.invalid/cert"}`, jsonFixture(t, claims))
	c := makeClient(t, withIDToken(t, raw), keyFixture(t, func(k map[string]any) {
		delete(k, "alg")
		delete(k, "use")
		delete(k, "key_ops")
	}), catalog(listed62))
	if g, err := runExchange(c); err != nil || g.Model != "gpt-6.2-sol" {
		t.Fatalf("valid token was rejected: %v", err)
	}
}

func TestExchangeRejectsBadSignaturesAndJWTEncoding(t *testing.T) {
	payload := jsonFixture(t, claimsFixture())
	valid := sign(t, fixtureHeader, payload)
	parts := strings.Split(valid, ".")
	for _, tc := range []struct {
		name, raw string
		fetchKeys bool
	}{
		{"algorithm none", b64([]byte(`{"alg":"none","kid":"fixture-key"}`)) + "." + parts[1] + ".", false},
		{"HS256 confusion", sign(t, `{"alg":"HS256","kid":"fixture-key"}`, payload), false},
		{"missing kid", sign(t, `{"alg":"RS256"}`, payload), false},
		{"duplicate alg", sign(t, `{"alg":"none","alg":"RS256","kid":"fixture-key"}`, payload), false},
		{"nonstandard critical header", sign(t, `{"alg":"RS256","kid":"fixture-key","crit":["b64"],"b64":false}`, payload), false},
		{"oversized JWT", strings.Repeat("x", 16385), false},
		{"padding", valid + "=", false},
		{"newline", valid + "\n", false},
		{"extra segment", valid + ".a", false},
		{"invalid signature", parts[0] + "." + parts[1] + "." + b64(make([]byte, 256)), true},
		{"tampered payload", parts[0] + "." + b64([]byte(strings.Replace(payload, "subject-1", "subject-2", 1))) + "." + parts[2], true},
		{"duplicate nonce", sign(t, fixtureHeader, `{"nonce":"wrong",`+payload[1:]), true},
		{"claim case mismatch", sign(t, fixtureHeader, strings.Replace(payload, `"iss"`, `"ISS"`, 1)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := []string{withIDToken(t, tc.raw)}
			if tc.fetchKeys {
				bodies = append(bodies, keyFixture(t, nil))
			}
			g, err := runExchange(makeClient(t, bodies...))
			requireFailure(t, g, err, "invalid ChatGPT ID token")
		})
	}
}

func TestExchangeRejectsBadSigningKeys(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"unknown kid", "kid", "unknown"},
		{"non-RSA key", "kty", "EC"},
		{"wrong algorithm", "alg", "RS512"},
		{"wrong use", "use", "enc"},
		{"cannot verify", "key_ops", []string{"sign"}},
		{"weak modulus", "n", "AQID"},
		{"even exponent", "e", "BA"},
		{"excessive exponent", "e", b64([]byte{0xff, 0xff, 0xff, 0xff})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := keyFixture(t, func(k map[string]any) { k[tc.field] = tc.value })
			g, err := runExchange(makeClient(t, tokenFixture(t, nil), keys))
			requireFailure(t, g, err, "invalid ChatGPT signing key")
		})
	}
	t.Run("duplicate matching keys", func(t *testing.T) {
		keys := strings.Replace(keyFixture(t, nil), `"old-key"`, `"fixture-key"`, 1)
		// Copy the verified key into both slots to specifically test ambiguity.
		_, matching, _ := strings.Cut(keys, `},`)
		keys = `{"keys":[` + strings.TrimSuffix(matching, `]}`) + "," + matching
		g, err := runExchange(makeClient(t, tokenFixture(t, nil), keys))
		requireFailure(t, g, err, "invalid ChatGPT signing key")
	})
}

func withIDToken(t *testing.T, raw string) string {
	t.Helper()
	return tokenFixture(t, func(m map[string]any) { m["id_token"] = raw })
}
