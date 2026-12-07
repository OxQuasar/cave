package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func openWebTestStore(t *testing.T) (context.Context, *store.Store) {
	t.Helper()
	dsn := os.Getenv("CAVE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CAVE_TEST_DATABASE_URL for PostgreSQL integration")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	schema := fmt.Sprintf("cave_web_test_%d", time.Now().UTC().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	appCfg := cfg.Copy()
	appCfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*appCfg)
	t.Cleanup(func() { db.Close() })
	st := store.New(db)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, st
}

func TestOpenAIPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	cookie, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	loginHash := []byte("fixture-login")
	const email = "keytest@example.test"
	if err := st.SetRootAdmins(ctx, []string{email}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLogin(ctx, email, loginHash, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	u, err := st.ConsumeLogin(ctx, loginHash, hash, nil, now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, p.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}

	const key = "sk-proj-do-not-leak-fixture"
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("incorrect OpenAI endpoint or credential")
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(key)) {
			t.Error("key sent in model context")
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Fixture reply"}]}]}}`)
			return
		}
		http.Error(w, "upstream may echo secrets: "+key, http.StatusUnauthorized)
	}))
	defer upstream.Close()
	var defaults int
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	svc := chatrun.Service{Store: st, Provider: func(string) ai.Provider { defaults++; return ai.Fake{} }, Log: log}
	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin, Chat: svc.ServeRun, Log: log, openAIProvider: func(key string) ai.Provider {
		p := ai.OpenAI(key)
		p.URL = upstream.URL + "/v1/responses"
		return p
	}})
	request := func(method, path, contentType, body, selection string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", contentType)
		r.Header.Set("X-Cave-AI-Selection", selection)
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, w.Code, status)
		}
		if strings.Contains(w.Body.String(), key) || strings.Contains(logs.String(), key) {
			t.Fatal("credential leaked")
		}
		return w
	}
	set := request("POST", openAIKeyPath, "application/x-www-form-urlencoded", "api_key="+key, "", 303)
	if set.Header().Get("Set-Cookie") != "" || calls.Load() != 0 {
		t.Fatal("saving a key called OpenAI or wrote a cookie")
	}
	home := request("GET", personalPath, "", "", "", 200).Body.String()
	_, rest, found := strings.Cut(home, `data-ai-selection="`)
	selection, _, _ := strings.Cut(rest, `"`)
	if !found || selection == "" || selection == defaultChatProvider {
		t.Fatal("homepage did not select OpenAI")
	}
	path := threadPath(thread.ID) + "/run"
	chat := func(selection string, status int) string {
		return request("POST", path, "application/json", `{"prompt":"Reply to this fixture"}`, selection, status).Body.String()
	}
	chat("", 412)
	if body := chat(selection, 200); !strings.Contains(body, "Fixture reply") || !strings.Contains(body, "event: done") {
		t.Fatal("OpenAI reply did not stream to the client")
	}
	if body := chat(selection, 200); !strings.Contains(body, "OpenAI rejected your API key") || !strings.Contains(body, "event: error") || strings.Contains(body, "event: done") {
		t.Fatal("OpenAI denial was not conveyed as a sanitized failed run")
	}
	if calls.Load() != 2 || defaults != 0 {
		t.Fatalf("upstream calls=%d; default calls=%d", calls.Load(), defaults)
	}
	request("POST", openAIKeyPath+"/remove", "application/x-www-form-urlencoded", "", "", 303)
	chat(selection, 412)
	request("POST", "/logout", "application/x-www-form-urlencoded", "", "", 303)
	request("POST", openAIKeyPath, "application/x-www-form-urlencoded", "api_key="+key, "", 401)
}
