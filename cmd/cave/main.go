package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/mailer"
	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
	"github.com/OxQuasar/cave/internal/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("Cave stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	approvalMode := env("CAVE_REQUIRE_APPROVAL", "no")
	if approvalMode != "yes" && approvalMode != "no" {
		return errors.New("CAVE_REQUIRE_APPROVAL must be yes or no")
	}
	if os.Getenv("CAVE_DATABASE_URL") == "" {
		return errors.New("CAVE_DATABASE_URL is required")
	}
	rememberedKeys, err := web.NewRememberedKeyCipher(os.Getenv("CAVE_REMEMBERED_KEY_SECRET"))
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", os.Getenv("CAVE_DATABASE_URL"))
	if err != nil {
		return errors.New("invalid PostgreSQL configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	st := store.New(db)
	initCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := st.Migrate(initCtx); err != nil {
		return fmt.Errorf("migrate PostgreSQL: %w", err)
	}
	if err := st.Seed(initCtx, os.Getenv("CAVE_ADMIN_EMAIL")); err != nil {
		return fmt.Errorf("seed pages: %w", err)
	}
	if err := st.SetRootAdmins(initCtx, strings.Split(os.Getenv("CAVE_ROOT_ADMIN_EMAILS"), ",")); err != nil {
		return fmt.Errorf("configure root admins: %w", err)
	}
	cancel()

	appURL := env("CAVE_APP_URL", "http://localhost:8080")
	previewURL := env("CAVE_PREVIEW_URL", "http://127.0.0.1:8081")
	secure, err := secureApp(appURL)
	if err != nil {
		return err
	}
	key, err := previewKey(secure, os.Getenv("CAVE_PREVIEW_KEY"))
	if err != nil {
		return err
	}
	pv, err := preview.New(st, appURL, previewURL, key)
	if err != nil {
		return err
	}
	requireTLS := os.Getenv("CAVE_SMTP_STARTTLS")
	if requireTLS != "" && requireTLS != "true" && requireTLS != "false" {
		return errors.New("CAVE_SMTP_STARTTLS must be true or false")
	}
	if secure && requireTLS != "true" {
		return errors.New("HTTPS deployments require SMTP STARTTLS")
	}
	mail, err := mailer.New(env("CAVE_SMTP_ADDR", "localhost:1025"), env("CAVE_MAIL_FROM", "cave@cave.test"), os.Getenv("CAVE_SMTP_USER"), os.Getenv("CAVE_SMTP_PASSWORD"), requireTLS == "true")
	if err != nil {
		return err
	}
	// Chat uses each member's own credential. "fake" adds a canned demo
	// provider for members without one; it is not a real model.
	aiProfile := env("CAVE_AI_PROVIDER", "off")
	chat := chatrun.Service{Store: st, Runs: new(chatrun.Runs), Lifetime: ctx, PreviewLink: pv.Link, Log: log}
	if key := strings.TrimSpace(os.Getenv("CAVE_BRAVE_SEARCH_KEY")); key != "" {
		chat.WebSearch = func(ctx context.Context, query string) ([]ai.WebResult, error) {
			return ai.SearchWeb(ctx, key, query)
		}
	}
	switch aiProfile {
	case "off":
	case "fake":
		chat.Default = ai.Fake{}
	default:
		return errors.New("CAVE_AI_PROVIDER must be off or fake")
	}
	shared, err := sharedAI()
	if err != nil {
		return err
	}
	app := web.New(st, web.Config{AppURL: appURL, PreviewURL: previewURL, Mailer: mail, Log: log,
		PreviewLink: pv.Link, CandidateLink: pv.CandidateLink, Chat: chat.ServeRun, ChatReplay: chat.Runs.ServeReplay,
		DefaultAIProfile: aiProfile, Shared: shared, RequireApproval: approvalMode == "yes",
		TrustProxyClientIP: os.Getenv("CAVE_TRUST_PROXY_CLIENT_IP") == "yes",
		WebSearchEnabled:   chat.WebSearch != nil, RememberedKeys: rememberedKeys})

	appAddr := env("CAVE_APP_ADDR", "127.0.0.1:8080")
	previewAddr := env("CAVE_PREVIEW_ADDR", "127.0.0.1:8081")
	l1, err := net.Listen("tcp", appAddr)
	if err != nil {
		return fmt.Errorf("listen for app: %w", err)
	}
	defer l1.Close()
	l2, err := net.Listen("tcp", previewAddr)
	if err != nil {
		return fmt.Errorf("listen for preview: %w", err)
	}
	defer l2.Close()
	s1, s2 := server(app, 2*time.Minute+15*time.Second), server(pv, 15*time.Second)
	goErrors := make(chan error, 2)
	go func() { goErrors <- s1.Serve(l1) }()
	go func() { goErrors <- s2.Serve(l2) }()
	go settleDeletions(ctx, st, log)
	sharedName := "off"
	if shared != nil {
		sharedName = shared.Name
	}
	log.Info("Cave listening", "app", appURL, "preview", previewURL, "ai", aiProfile, "shared_ai", sharedName, "require_approval", approvalMode, "remember_ai_credentials", rememberedKeys != nil)
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-goErrors:
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
	}
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	defer s1.Close()
	defer s2.Close()
	return errors.Join(serveErr, s1.Shutdown(shutdown), s2.Shutdown(shutdown))
}

// sharedAI configures Cave's shared account from the environment. It speaks
// the Anthropic Messages format by base URL, like a nous provider; the
// default is DeepSeek. Thinking is off unless set, to keep runs short. Root
// admins pick among CAVE_SHARED_AI_MODELS; the first is the default.
func sharedAI() (*web.SharedAI, error) {
	key := os.Getenv("CAVE_SHARED_AI_KEY")
	if key == "" {
		return nil, nil
	}
	base := env("CAVE_SHARED_AI_BASE_URL", ai.DeepSeekBaseURL)
	if u, err := url.Parse(base); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("CAVE_SHARED_AI_BASE_URL must be an HTTPS URL")
	}
	thinking := env("CAVE_SHARED_AI_THINKING", "disabled")
	if thinking != "enabled" && thinking != "disabled" {
		return nil, errors.New("CAVE_SHARED_AI_THINKING must be enabled or disabled")
	}
	var models []ai.Model
	for _, id := range strings.Split(env("CAVE_SHARED_AI_MODELS", "deepseek-v4-pro,deepseek-flash"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			models = append(models, ai.Model{ID: id})
		}
	}
	if len(models) == 0 {
		return nil, errors.New("CAVE_SHARED_AI_MODELS must list at least one model")
	}
	provider := ai.AnthropicCompatible(base, key, "", thinking)
	return &web.SharedAI{Name: env("CAVE_SHARED_AI_NAME", "DeepSeek"), Models: models,
		Provider: func(m ai.Model) ai.Provider { return provider.With(m) }}, nil
}

func server(h http.Handler, maxWrite time.Duration) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: maxWrite, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, DisableGeneralOptionsHandler: true}
}

func secureApp(raw string) (bool, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || u.Hostname() == "127.0.0.1"))) {
		return false, errors.New("HTTPS is required for a non-local CAVE_APP_URL")
	}
	return u.Scheme == "https", nil
}

func previewKey(secure bool, value string) ([]byte, error) {
	if value == "" && !secure {
		key := make([]byte, 32)
		_, err := rand.Read(key)
		return key, err
	}
	key, err := hex.DecodeString(value)
	if err != nil || len(key) != 32 {
		return nil, errors.New("CAVE_PREVIEW_KEY must be a hex-encoded 32-byte key (required for HTTPS)")
	}
	return key, nil
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// settleDeletions closes community deletions whose member week has ended:
// volunteers become admins, or the community is deleted.
func settleDeletions(ctx context.Context, st *store.Store, log *slog.Logger) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		if n, err := st.SettleDeletions(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Error("settle community deletions", "error", err)
		} else if n > 0 {
			log.Info("settled community deletions", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
