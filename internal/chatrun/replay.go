package chatrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	replayTTL  = 3 * time.Minute
	maxRuns    = 128
	maxReplay  = 4 << 20 // Room for 64 KiB of visible text even in one-byte SSE deltas.
	streamPing = 10 * time.Second
)

var errReplayLimit = errors.New("chat event buffer exceeded its limit")

// Runs keeps short-lived, owner-scoped streams on the one Cave app instance.
// It stores only emitted events, not prompts, uploads or provider credentials.
type Runs struct {
	mu   sync.Mutex
	byID map[string]*replay
}

// WithStreamAccess provides a check for private streams that outlive a single
// authentication lookup. A nil check is allowed only for internal callers.
func WithStreamAccess(r *http.Request, check func(context.Context) bool) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), streamAccessKey{}, check))
}

type streamAccessKey struct{}

type replay struct {
	threadID, userID string
	mu               sync.Mutex
	events           [][]byte // Immutable SSE frames, with monotonically increasing IDs.
	bytes            int
	closed           bool
	endedAt          time.Time // Protected by Runs.mu; zero while active.
	terminal         bool
	changed          chan struct{}
}

func (rs *Runs) begin(id string, t store.Thread, u store.User) (*replay, int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.byID[id] != nil {
		return nil, http.StatusConflict
	}
	if len(rs.byID) >= maxRuns {
		var oldestID string
		var oldest time.Time
		for key, candidate := range rs.byID {
			if !candidate.endedAt.IsZero() && (oldest.IsZero() || candidate.endedAt.Before(oldest)) {
				oldestID, oldest = key, candidate.endedAt
			}
		}
		if oldest.IsZero() {
			return nil, http.StatusServiceUnavailable
		}
		delete(rs.byID, oldestID)
	}
	if rs.byID == nil {
		rs.byID = make(map[string]*replay)
	}
	run := &replay{threadID: t.ID, userID: u.ID, changed: make(chan struct{})}
	rs.byID[id] = run
	return run, 0
}

func (rs *Runs) finish(id string, run *replay) {
	if !run.terminal {
		_ = run.send("error", map[string]string{"message": runError(nil)})
	}
	run.mu.Lock()
	run.closed = true
	close(run.changed)
	run.mu.Unlock()
	rs.mu.Lock()
	run.endedAt = time.Now().UTC()
	rs.mu.Unlock()
	time.AfterFunc(replayTTL, func() {
		rs.mu.Lock()
		if rs.byID[id] == run {
			delete(rs.byID, id)
		}
		rs.mu.Unlock()
	})
}

func (rs *Runs) ServeReplay(w http.ResponseWriter, r *http.Request, u store.User, t store.Thread) {
	after, err := strconv.Atoi(r.URL.Query().Get("after"))
	if err != nil || after < 0 {
		http.Error(w, "Invalid chat event cursor.", http.StatusBadRequest)
		return
	}
	rs.mu.Lock()
	run := rs.byID[r.PathValue("runID")]
	rs.mu.Unlock()
	if run == nil || run.userID != u.ID || run.threadID != t.ID {
		http.NotFound(w, r)
		return
	}
	run.watch(w, r.Context(), after)
}

func (r *replay) send(name string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Reserve room for the final error even if a provider emits too many tiny events.
	if name != "error" && name != "done" && r.bytes+len(payload)+64 > maxReplay {
		return errReplayLimit
	}
	var frame bytes.Buffer
	fmt.Fprintf(&frame, "id: %d\nevent: %s\ndata: %s\n\n", len(r.events)+1, name, payload)
	r.events = append(r.events, frame.Bytes())
	r.bytes += frame.Len()
	r.terminal = name == "done" || name == "error"
	close(r.changed)
	r.changed = make(chan struct{})
	return nil
}

func (r *replay) watch(w http.ResponseWriter, ctx context.Context, after int) {
	r.mu.Lock()
	invalid := after > len(r.events)
	r.mu.Unlock()
	if invalid {
		http.Error(w, "Invalid chat event cursor.", http.StatusBadRequest)
		return
	}
	setStreamHeaders(w)
	controller := http.NewResponseController(w)
	ping := time.NewTicker(streamPing)
	defer ping.Stop()
	// Open the connection even before the model produces its first event.
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil || controller.Flush() != nil {
		return
	}
	check, _ := ctx.Value(streamAccessKey{}).(func(context.Context) bool)
	nextCheck := time.Time{}
	for ctx.Err() == nil {
		if check != nil && time.Now().UTC().After(nextCheck) {
			if !check(ctx) {
				return
			}
			nextCheck = time.Now().UTC().Add(streamPing)
		}
		r.mu.Lock()
		end := len(r.events)
		if r.terminal && !r.closed {
			end-- // Don't report completion before the worker releases the thread lock.
		}
		frames, closed, changed := r.events[after:max(after, end)], r.closed, r.changed
		r.mu.Unlock()
		if len(frames) != 0 {
			for _, frame := range frames {
				if _, err := w.Write(frame); err != nil {
					return
				}
			}
			after += len(frames)
			if controller.Flush() != nil {
				return
			}
		}
		if closed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ping.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || controller.Flush() != nil {
				return
			}
		}
	}
}
