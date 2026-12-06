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
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/OxQuasar/cave/internal/chatrun"
	"github.com/OxQuasar/cave/internal/funding"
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
	if os.Getenv("CAVE_DATABASE_URL") == "" {
		return errors.New("CAVE_DATABASE_URL is required")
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
		return fmt.Errorf("seed Hacker House: %w", err)
	}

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
	fund, err := funding.FromEnv(os.Getenv, st, log)
	if err != nil {
		return err
	}
	chat := chatrun.Service{Store: st, Provider: fund.Provider, PreviewLink: pv.Link, Log: log}
	webConfig := web.Config{AppURL: appURL, PreviewURL: previewURL, Mailer: mail, Log: log, PreviewLink: pv.Link, Chat: chat.ServeRun}

	appAddr := env("CAVE_APP_ADDR", "127.0.0.1:8080")
	previewAddr := env("CAVE_PREVIEW_ADDR", "127.0.0.1:8081")
	l1, err := net.Listen("tcp", appAddr)
	if err != nil {
		return fmt.Errorf("listen for app: %w", err)
	}
	defer l1.Close()
	if err := configureChatGPT(initCtx, st, &webConfig, l1.Addr().(*net.TCPAddr), os.Getenv("CAVE_CHATGPT")); err != nil {
		return err
	}
	cancel()
	app := web.New(st, webConfig)
	l2, err := net.Listen("tcp", previewAddr)
	if err != nil {
		return fmt.Errorf("listen for preview: %w", err)
	}
	defer l2.Close()
	s1, s2 := server(app, 2*time.Minute+15*time.Second), server(pv, 15*time.Second)
	goErrors := make(chan error, 2)
	go func() { goErrors <- s1.Serve(l1) }()
	go func() { goErrors <- s2.Serve(l2) }()
	log.Info("Cave listening", "app", appURL, "preview", previewURL, "ai", fund.Profile())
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

func configureChatGPT(ctx context.Context, st *store.Store, c *web.Config, listener *net.TCPAddr, mode string) error {
	switch mode {
	case "", "off":
		return nil
	case "local", "loopback-published":
	default:
		return errors.New("CAVE_CHATGPT must be off, local, or loopback-published")
	}
	callback, err := web.ChatGPTCallbackURL(c.AppURL)
	if err != nil {
		return err
	}
	port := 80
	if callback.Port() != "" {
		port, _ = strconv.Atoi(callback.Port()) // ChatGPTCallbackURL has validated the port.
	}
	// Compose forwards only from the host's 127.0.0.1; the container listener
	// is on a bridge and may use a different port. Never use this mode for a
	// publicly reachable or reverse-proxied app.
	if mode == "local" && (!listener.IP.Equal(net.IPv4(127, 0, 0, 1)) || listener.Port != port) {
		return errors.New("CAVE_CHATGPT=local requires CAVE_APP_ADDR on 127.0.0.1 at the CAVE_APP_URL port")
	}
	id, err := st.ChatGPTHostID(ctx)
	if err != nil {
		return fmt.Errorf("load ChatGPT installation ID: %w", err)
	}
	c.ChatGPTHostID = "urn:uuid:" + id
	return nil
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
