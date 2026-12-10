package preview

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const grantTTL = 5 * time.Minute

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Link returns an absolute bearer URL for an exact snapshot. The caller must
// authorize access before minting or disclosing it. Invalid IDs return "".
func (s *Server) Link(pageID, revisionID string) string {
	if !uuid.MatchString(pageID) || !uuid.MatchString(revisionID) {
		return ""
	}
	return s.snapshotLink("p", pageID, revisionID, s.now().Add(grantTTL))
}

func (s *Server) snapshotLink(route, pageID, id string, expiry time.Time) string {
	payload := pageID + "." + id + "." + strconv.FormatInt(expiry.Unix(), 10)
	return s.origin + "/" + route + "/" + payload + "." + s.sign(grantPayload(route, payload)) + "/index.html"
}

func grantPayload(route, payload string) string {
	if route == "p" {
		return payload
	}
	return route + "/" + payload
}

func (s *Server) verifyGrant(grant string) (pageID, revisionID string, ok bool) {
	return s.verifySnapshot("p", grant)
}

func (s *Server) verifySnapshot(route, grant string) (pageID, revisionID string, ok bool) {
	const uuidLen = 36
	// Two UUIDs, up to 19 decimal digits for a positive Unix second, three
	// separators, and an unpadded base64url SHA-256 tag (43 bytes).
	if len(grant) > 2*uuidLen+19+3+43 {
		return "", "", false
	}
	parts := strings.Split(grant, ".")
	if len(parts) != 4 || !uuid.MatchString(parts[0]) || !uuid.MatchString(parts[1]) {
		return "", "", false
	}
	expiry, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || expiry <= 0 || strconv.FormatInt(expiry, 10) != parts[2] || expiry <= s.now().Unix() {
		return "", "", false
	}
	payload := grant[:len(grant)-len(parts[3])-1]
	if !hmac.Equal([]byte(parts[3]), []byte(s.sign(grantPayload(route, payload)))) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func (s *Server) sign(payload string) string {
	mac := hmac.New(sha256.New, s.key)
	_, _ = io.WriteString(mac, "cave-preview/v1:"+s.origin+"/"+payload)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
