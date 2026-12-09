package web

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// storageFrameURL gives one iframe navigation a capability that other opaque
// documents cannot guess. Fragments are not sent to the preview server.
func storageFrameURL(raw string) string {
	if raw == "" {
		return ""
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	return strings.SplitN(raw, "#", 2)[0] + "#cave-storage=" + hex.EncodeToString(nonce[:])
}

func (v view) PageStorage() bool { return v.ExternalApps && v.Screen != "review" }
