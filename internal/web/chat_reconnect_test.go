package web

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/store"
)

func TestChatReconnectPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	login := func(email string) (store.User, string) {
		t.Helper()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !u.Approved {
			if err := submitFixtureEntry(ctx, st, u.ID, "Reconnect fixture", "Fixture", "en", store.EntryOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return u, token
	}
	u, owner := login("reconnect@cave.test")
	_, other := login("reconnect-peer@cave.test")
	p, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	proceed := make(chan struct{})
	var calls atomic.Int32
	svc := chatrun.Service{Store: st, Runs: new(chatrun.Runs), Lifetime: ctx, Default: turnFunc(func(ctx context.Context, req ai.Request) (ai.Turn, error) {
		if calls.Add(1) == 1 {
			if err := req.OnText("Before disconnect. "); err != nil {
				return ai.Turn{}, err
			}
			select {
			case <-proceed:
			case <-ctx.Done():
				return ai.Turn{}, ctx.Err()
			}
			return ai.Turn{Text: "Before disconnect. ", Calls: []ai.ToolCall{{ID: "write", Name: "apply", Input: []byte(`{"changes":[{"op":"write","path":"index.html","content":"Saved once"}]}`)}}}, nil
		}
		return ai.Turn{Text: "After disconnect."}, nil
	})}
	const origin, runID = "https://cave.example", "6e61dc2f-f587-428e-8116-3a370b4b8151"
	srv := httptest.NewServer(New(st, Config{AppURL: origin, DefaultAIProfile: "fake", Chat: svc.ServeRun, ChatReplay: svc.Runs.ServeReplay}))
	defer srv.Close()
	path := threadPath(thread.ID)
	request := func(c context.Context, method, target, token string, status int) *http.Response {
		t.Helper()
		var body io.Reader
		if method == "POST" {
			body = strings.NewReader(`{"prompt":"Update my page"}`)
		}
		r, err := http.NewRequestWithContext(c, method, srv.URL+target, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: token})
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Cave-Run-ID", runID)
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			res.Body.Close()
			t.Fatalf("%s %s: got %d, want %d", method, target, res.StatusCode, status)
		}
		return res
	}
	first, disconnect := context.WithCancel(ctx)
	defer disconnect()
	res := request(first, "POST", path+"/run", owner, 200)
	scan := bufio.NewScanner(res.Body)
	var seen bool
	for scan.Scan() {
		if strings.Contains(scan.Text(), "Before disconnect.") {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("first response did not stream a partial reply", scan.Err())
	}
	disconnect()
	res.Body.Close()
	resume := path + "/runs/" + runID + "?after=2"
	request(ctx, "GET", resume, "", 401).Body.Close()
	request(ctx, "GET", resume, other, 404).Body.Close()
	request(ctx, "POST", path+"/run", owner, 409).Body.Close()
	close(proceed)
	res = request(ctx, "GET", resume, owner, 200)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	got := string(body)
	if err != nil || strings.Contains(got, "Before disconnect.") || strings.Contains(got, "event: ready") ||
		!strings.Contains(got, "After disconnect.") || strings.Count(got, "event: preview_updated") != 1 || !strings.Contains(got, "event: done") {
		t.Fatalf("unexpected replay: %s (%v)", got, err)
	}
	// The terminal event is delivered after release: a duplicate POST still
	// cannot re-run the same ID, and late viewers can replay the completed run.
	request(ctx, "POST", path+"/run", owner, 409).Body.Close()
	late := request(ctx, "GET", resume, owner, 200)
	defer late.Body.Close()
	again, err := io.ReadAll(late.Body)
	if err != nil || string(again) != got || calls.Load() != 2 {
		t.Fatalf("replay restarted the model or changed events: calls %d, %v", calls.Load(), err)
	}
	messages, err := st.Messages(ctx, thread.ID)
	if err != nil || len(messages) != 2 || messages[0].Content != "Update my page" || messages[1].Content != "Before disconnect. After disconnect." {
		t.Fatalf("unexpected saved transcript: %+v (%v)", messages, err)
	}
}
