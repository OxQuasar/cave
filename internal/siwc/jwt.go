package siwc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

func (c Client) verifyIDToken(ctx context.Context, raw, clientID, nonce, accessToken string) error {
	invalid := errors.New("invalid ChatGPT ID token")
	if len(raw) > maxToken {
		return invalid
	}
	headerPart, rest, ok := strings.Cut(raw, ".")
	if !ok {
		return invalid
	}
	claimsPart, sigPart, ok := strings.Cut(rest, ".")
	if !ok {
		return invalid
	}
	headerJSON, ok := decodeBase64URL(headerPart)
	if !ok {
		return invalid
	}
	header := parseObject(headerJSON)
	kid := header.text("kid")
	if header.text("alg") != "RS256" || !visibleASCII(kid, 256) || header["crit"] != nil || header["b64"] != nil {
		return invalid
	}
	sig, ok := decodeBase64URL(sigPart)
	if !ok || len(sig) < 256 || len(sig) > 1024 {
		return invalid
	}
	payload, ok := decodeBase64URL(claimsPart)
	if !ok {
		return invalid
	}

	key, err := c.signingKey(ctx, kid)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(raw[:len(raw)-len(sigPart)-1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil {
		return invalid
	}
	if !validIdentityClaims(parseObject(payload), clientID, nonce, accessToken, c.clock().Unix()) {
		return invalid
	}
	return nil
}

func (c Client) signingKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	jwks, err := c.requestObject(ctx, "signing keys", http.MethodGet, jwksURL, "", "", maxJWKSBody)
	if err != nil {
		return nil, err
	}
	var keys []json.RawMessage
	if json.Unmarshal(jwks["keys"], &keys) != nil {
		return nil, errors.New("invalid ChatGPT signing keys response")
	}
	invalid := errors.New("invalid ChatGPT signing key")
	var selected *rsa.PublicKey
	for _, raw := range keys {
		key := parseObject(raw)
		if key == nil {
			return nil, invalid
		}
		if key.text("kid") != kid {
			continue
		}
		if selected != nil || key.text("kty") != "RSA" ||
			(key["alg"] != nil && key.text("alg") != "RS256") ||
			(key["use"] != nil && key.text("use") != "sig") {
			return nil, invalid
		}
		if raw := key["key_ops"]; raw != nil {
			var ops []string
			if json.Unmarshal(raw, &ops) != nil || !slices.Contains(ops, "verify") {
				return nil, invalid
			}
		}
		nBytes, okN := decodeBase64URL(key.text("n"))
		eBytes, okE := decodeBase64URL(key.text("e"))
		if !okN || !okE || len(nBytes) < 256 || len(nBytes) > 1024 || len(eBytes) > 4 || nBytes[0] == 0 || eBytes[0] == 0 {
			return nil, invalid
		}
		n := new(big.Int).SetBytes(nBytes)
		e := new(big.Int).SetBytes(eBytes).Int64()
		if n.BitLen() < 2048 || n.Bit(0) == 0 || e < 3 || e > 2147483647 || e%2 == 0 {
			return nil, invalid
		}
		selected = &rsa.PublicKey{N: n, E: int(e)}
	}
	if selected == nil {
		return nil, invalid
	}
	return selected, nil
}

func validIdentityClaims(claims object, clientID, nonce, accessToken string, now int64) bool {
	const clockSkew = 5 // seconds; never use leeway to accept an expired token
	issuedAt, exp := claims.integer("iat"), claims.integer("exp")
	if claims.text("iss") != issuer || strings.TrimSpace(claims.text("sub")) == "" ||
		subtle.ConstantTimeCompare([]byte(claims.text("nonce")), []byte(nonce)) != 1 ||
		issuedAt <= 0 || issuedAt > now+clockSkew || exp <= now || exp <= issuedAt {
		return false
	}
	if claims["nbf"] != nil {
		nbf := claims.integer("nbf")
		if nbf <= 0 || nbf > now+clockSkew || nbf >= exp {
			return false
		}
	}
	if claims["sid"] != nil && strings.TrimSpace(claims.text("sid")) == "" {
		return false
	}
	// Only this attempt's issued client is trusted as an audience. OIDC
	// permits either a string or an array with one entry for that case.
	if claims.text("aud") != clientID {
		var audience []string
		if json.Unmarshal(claims["aud"], &audience) != nil || len(audience) != 1 || audience[0] != clientID {
			return false
		}
	}
	if claims["azp"] != nil && claims.text("azp") != clientID {
		return false
	}
	if claims["at_hash"] != nil {
		digest := sha256.Sum256([]byte(accessToken))
		expected := base64.RawURLEncoding.EncodeToString(digest[:len(digest)/2])
		if subtle.ConstantTimeCompare([]byte(claims.text("at_hash")), []byte(expected)) != 1 {
			return false
		}
	}
	return true
}

func decodeBase64URL(s string) ([]byte, bool) {
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return b, err == nil
}

// Match member names exactly and reject duplicates rather than using
// encoding/json's case-insensitive struct matching or last-name-wins behavior.
type object map[string]json.RawMessage

func parseObject(raw []byte) object {
	if !utf8.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return nil
	}
	o := make(object)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || o[key] != nil {
			return nil
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil
		}
		o[key] = value
	}
	if last, err := d.Token(); err != nil || last != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); err != io.EOF {
		return nil
	}
	return o
}

func (o object) text(key string) string {
	var s string
	if json.Unmarshal(o[key], &s) != nil {
		return ""
	}
	return s
}

func (o object) integer(key string) int64 {
	var n int64
	if json.Unmarshal(o[key], &n) != nil {
		return 0
	}
	return n
}
