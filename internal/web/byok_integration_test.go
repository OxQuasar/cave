package web

import (
	"bytes"
	"context"
	"database/sql"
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
	return context.WithValue(ctx, fixtureDBKey{}, db), st
}

type fixtureDBKey struct{}

const fixturePassword = "A long fixture password"

// Most integration tests exercise features after authentication; provision a
// session directly through the store instead of repeating the HTTP auth flow.
func openFixtureSession(ctx context.Context, st *store.Store, email string, sessionHash []byte, expires time.Time) (store.User, error) {
	password, err := st.PasswordHash(ctx, email)
	if err != nil {
		return store.User{}, err
	}
	if len(password) != 0 {
		return st.SignInPassword(ctx, email, password, sessionHash, nil, expires)
	}
	proof := []byte("test-proof:" + email)
	now := time.Now().UTC()
	recoverable, _, err := st.EmailFlowStatus(ctx, email, store.EmailReset)
	if err != nil {
		return store.User{}, err
	}
	if recoverable {
		if err := st.IssueEmailToken(ctx, email, store.EmailReset, proof, expires); err != nil {
			return store.User{}, err
		}
		password = []byte(fixturePassword)
		if _, err := st.ResetPassword(ctx, proof, password, now); err != nil {
			return store.User{}, err
		}
		return st.SignInPassword(ctx, email, password, sessionHash, nil, expires)
	}
	if err := st.IssueEmailToken(ctx, email, store.EmailSignup, proof, expires); err != nil {
		return store.User{}, err
	}
	return st.VerifySignup(ctx, proof, sessionHash, nil, now, expires)
}

func submitFixtureEntry(ctx context.Context, st *store.Store, userID, alias, intro, lang string, options store.EntryOptions) error {
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	if err := db.QueryRowContext(ctx, `SELECT session_hash FROM sessions WHERE user_id = $1 ORDER BY expires_at DESC LIMIT 1`, userID).Scan(&options.SessionHash); err != nil {
		return err
	}
	options.PasswordHash = []byte(fixturePassword)
	return st.SubmitEntry(ctx, userID, alias, intro, lang, options)
}

func TestOpenAIPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	cookie, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	const email = "keytest@example.test"
	if err := st.SetRootAdmins(ctx, []string{email}); err != nil {
		t.Fatal(err)
	}
	u, err := openFixtureSession(ctx, st, email, hash, time.Now().UTC().Add(time.Minute))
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
		if !bytes.Contains(body, []byte(`"model":"gpt-6.2-sol"`)) || !bytes.Contains(body, []byte(`"reasoning":{"effort":"low"}`)) {
			t.Errorf("run did not use the member's model choice: %.200s", body)
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Fixture reply"}]}],"usage":{"input_tokens":1200,"input_tokens_details":{"cached_tokens":800},"output_tokens":7}}}`)
			return
		}
		http.Error(w, "upstream may echo secrets: "+key, http.StatusUnauthorized)
	}))
	defer upstream.Close()
	var defaults int
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	svc := chatrun.Service{Store: st, Log: log, Default: turnFunc(func(ctx context.Context, req ai.Request) (ai.Turn, error) {
		defaults++
		return ai.Fake{}.Turn(ctx, req)
	})}
	const origin = "https://cave.example"
	h := New(st, Config{AppURL: origin, Chat: svc.ServeRun, Log: log, providerFor: func(c aiCredential) ai.Provider {
		p := providerFor(c).(ai.OpenAIProvider)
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
	request("POST", personalPath+"/ai-model", "application/x-www-form-urlencoded", "model=claude-opus-5-5", "", 400) // Not an OpenAI model.
	request("POST", personalPath+"/ai-model", "application/x-www-form-urlencoded", "model=gpt-6.2-sol", "", 303)
	if settings := request("GET", aiSettings, "", "", "", 200).Body.String(); !strings.Contains(settings, `<option value="gpt-6.2-sol" selected>`) {
		t.Fatal("AI settings do not show the chosen model")
	}
	home := request("GET", personalPath+"?view=draft", "", "", "", 200).Body.String()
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
	if body := chat(selection, 200); !strings.Contains(body, "Fixture reply") || !strings.Contains(body, "event: done") ||
		!strings.Contains(body, `event: usage`+"\n"+`data: {"input":1200,"cached":800,"cum_new":400}`) {
		t.Fatal("OpenAI reply or its usage did not stream to the client")
	}
	if usage, err := st.ThreadUsage(ctx, thread.ID); err != nil || usage.Calls != 1 || usage.Input != 1200 || usage.Output != 7 ||
		usage.LastRunNew == nil || *usage.LastRunNew != 400 {
		t.Fatalf("usage was not recorded for the thread: %+v, %v", usage, err)
	}
	if home := request("GET", personalPath+"?view=draft", "", "", "", 200).Body.String(); !strings.Contains(home, `data-usage="1 800 400"`) ||
		!strings.Contains(home, `data-transcript-bytes="34"`) { // "Reply to this fixture" + "Fixture reply"
		t.Fatal("homepage chat does not show the transcript length and recorded cache usage")
	}
	if body := chat(selection, 200); !strings.Contains(body, "The AI provider rejected your API key") || !strings.Contains(body, "event: error") || strings.Contains(body, "event: done") {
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
