package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestChatHistoryPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin = "https://cave.example"
	const ownerEmail, peerEmail = "history@cave.test", "history-peer@cave.test"
	if err := st.SetRootAdmins(ctx, []string{ownerEmail, peerEmail}); err != nil {
		t.Fatal(err)
	}
	login := func(email string) (string, store.User) {
		t.Helper()
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateLogin(ctx, email, []byte(email), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, []byte(email), hash, nil, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return token, u
	}
	owner, u := login(ownerEmail)
	peer, other := login(peerEmail)
	p, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	q, err := st.PersonalPage(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDraft(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.CommitAIEdit(ctx, d, map[string]string{"index.html": "A retained edit"}, true)
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The full transcript counts even messages outside the rendered 200-row tail.
	var transcriptBytes int
	for i := range 201 {
		msg := "历史🙂"
		if i == 200 {
			msg = "First private chat <script>"
		}
		role := "user"
		if i%2 != 0 {
			role = "assistant"
		}
		if err := st.AppendMessage(ctx, first.ID, role, msg); err != nil {
			t.Fatal(err)
		}
		transcriptBytes += len(msg)
	}
	if err := st.AppendMessage(ctx, first.ID, "tool", "not part of the conversation"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordUsage(ctx, first.ID, u.ID, store.AIUsage{Source: "shared", Model: "fixture", Input: 10, Output: 5}); err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, DefaultAIProfile: "fake"})
	request := func(method, path, cookie string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Cave-Chat-Panel", "1")
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: got %d, want %d (cache %q)", method, path, w.Code, want, w.Header().Get("Cache-Control"))
		}
		return w.Body.String()
	}
	show := func(body string, active store.Thread) {
		t.Helper()
		if !strings.Contains(body, `data-chat-panel data-thread="`+active.ID+`"`) || !strings.Contains(body, chatTime(active.CreatedAt)) || strings.Contains(body, "<!doctype") {
			t.Fatal("fragment should select the requested chat and show its UTC start time")
		}
	}
	base := "/pages/" + p.ID + "/threads"
	body := request(http.MethodPost, base+"?from=home", owner, 200)
	second, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil || second.ID == first.ID {
		t.Fatalf("could not select newly created chat: %v", err)
	}
	show(body, second)
	if strings.Contains(body, "First private chat") || !strings.Contains(body, `data-transcript-bytes="0"`) {
		t.Fatal("new chat inherited the previous transcript or length")
	}
	body = request(http.MethodGet, base+"?from=home&thread="+first.ID, owner, 200)
	show(body, first)
	if !strings.Contains(body, "First private chat &lt;script&gt;") || !strings.Contains(body, `aria-current="page"`) {
		t.Fatal("opening history did not render the selected private transcript")
	}
	if !strings.Contains(body, `data-transcript-bytes="`+strconv.Itoa(transcriptBytes)+`"`) {
		t.Fatal("token estimate did not use full transcript length, independently of provider usage")
	}
	request(http.MethodGet, base+"?from=home&thread="+first.ID, peer, 404)
	request(http.MethodPost, "/pages/"+q.ID+"/threads/"+first.ID+"/delete?from=home", peer, 404)
	request(http.MethodPost, "/pages/"+q.ID+"/threads/"+first.ID+"/delete", owner, 404)
	deleteFirst := base + "/" + first.ID + "/delete?from=home&thread=" + first.ID
	release, err := st.HoldThread(ctx, first.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	request(http.MethodPost, deleteFirst, owner, 409)
	release()
	show(request(http.MethodPost, deleteFirst, owner, 200), second)
	request(http.MethodGet, base+"?from=home&thread="+first.ID, owner, 404)
	request(http.MethodGet, threadPath(first.ID), owner, 404)
	if err := st.AppendMessage(ctx, first.ID, "assistant", "Late reply"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted thread accepted a message: %v", err)
	}
	if messages, err := st.Messages(ctx, first.ID); err != nil || len(messages) != 0 {
		t.Fatalf("deleted thread retained messages: %d, %v", len(messages), err)
	}
	if usage, err := st.ThreadUsage(ctx, first.ID); err != nil || usage.Input != 10 || usage.Output != 5 {
		t.Fatalf("deletion changed usage: %+v, %v", usage, err)
	}
	if current, err := st.GetDraft(ctx, p.ID, u.ID); err != nil || current.HeadID != saved.ID || !current.CanUndoAI {
		t.Fatalf("deletion changed the draft or undo: %+v, %v", current, err)
	}
	body = request(http.MethodPost, base+"/"+second.ID+"/delete?from=home&thread="+second.ID, owner, 200)
	if !strings.Contains(body, `data-chat-panel data-thread=""`) || strings.Contains(body, "chat-compose") {
		t.Fatal("deleting the last chat should leave an empty editor")
	}
	if empty, err := st.DefaultThread(ctx, p.ID, u.ID); err != nil || empty.ID != "" {
		t.Fatalf("reopening automatically recreated a deleted chat: %+v, %v", empty, err)
	}
}
