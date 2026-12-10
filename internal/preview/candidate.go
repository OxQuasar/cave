package preview

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

const maxCandidates = 24

type candidate struct {
	files   store.MergeCandidate
	expires time.Time
}

type candidates struct {
	mu    sync.Mutex
	items map[string]candidate
}

// CandidateLink accepts an unsaved, already authorized merge snapshot. Like
// revision links, its URL is a short-lived bearer grant on the preview origin.
// Memory is bounded; a refresh recreates an expired or evicted candidate.
func (s *Server) CandidateLink(pageID string, files store.MergeCandidate) string {
	if !uuid.MatchString(pageID) {
		return ""
	}
	var raw [16]byte
	rand.Read(raw[:])
	v := hex.EncodeToString(raw[:])
	id := v[:8] + "-" + v[8:12] + "-" + v[12:16] + "-" + v[16:20] + "-" + v[20:]
	now := s.now()
	entry := candidate{files: files, expires: now.Add(grantTTL)}
	c := &s.candidates
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]candidate)
	}
	var oldest string
	for key, item := range c.items {
		if !item.expires.After(now) {
			delete(c.items, key)
		} else if oldest == "" || item.expires.Before(c.items[oldest].expires) {
			oldest = key
		}
	}
	if len(c.items) >= maxCandidates {
		delete(c.items, oldest)
	}
	c.items[id] = entry
	return s.snapshotLink("merge", pageID, id, entry.expires)
}

func (s *Server) candidate(id string) (store.MergeCandidate, bool) {
	c := &s.candidates
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.items[id]
	if !ok || !v.expires.After(s.now()) {
		delete(c.items, id)
		return store.MergeCandidate{}, false
	}
	return v.files, true
}
