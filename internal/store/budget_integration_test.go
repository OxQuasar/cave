package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/OxQuasar/cave/internal/store"
)

// CAVE_TEST_DATABASE_URL must point at a disposable PostgreSQL database. Each
// test run uses a fresh isolated schema so it can be repeated without reset.
func TestFundingPostgreSQL(t *testing.T) {
	dsn := os.Getenv("CAVE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CAVE_TEST_DATABASE_URL for PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("cave_test_%d", time.Now().UTC().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(c, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	// A startup parameter applies on every connection in the pool.
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	s := store.New(db)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	emails := []string{"demo1@example.test", "demo2@example.test"}
	if err := s.SetRootAdmins(ctx, emails); err != nil {
		t.Fatal(err)
	}
	user := func(n int) string {
		t.Helper()
		now := time.Now().UTC()
		if err := s.CreateLogin(ctx, emails[n-1], []byte{byte(n)}, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := s.ConsumeLogin(ctx, []byte{byte(n)}, []byte{byte(n), 1}, nil, now, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	a, b := user(1), user(2)
	for _, tc := range []struct {
		name              string
		users             []string
		userCap, eventCap int64
	}{
		{"user", []string{a, a}, 10, 100}, {"event", []string{a, b}, 100, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				id  string
				err error
			}
			ch := make(chan result, 2)
			var ready sync.WaitGroup
			ready.Add(2)
			for _, u := range tc.users {
				go func() {
					ready.Done()
					ready.Wait()
					id, err := s.Reserve(ctx, u, "siliconflow", "CNY", 7, tc.userCap, tc.eventCap)
					ch <- result{id, err}
				}()
			}
			var wins []string
			for range tc.users {
				r := <-ch
				if r.err == nil {
					wins = append(wins, r.id)
				} else if !errors.Is(r.err, store.ErrBudget) {
					t.Error(r.err)
				}
			}
			if len(wins) != 1 {
				t.Fatalf("accepted %d concurrent reservations; want 1", len(wins))
			}
			if err := s.Settle(ctx, wins[0], 0); err != nil {
				t.Fatal(err)
			}
		})
	}
	id, err := s.Reserve(ctx, a, "siliconflow", "CNY", 7, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Settle(ctx, id, 8); !errors.Is(err, store.ErrBudget) {
		t.Fatalf("overrun was not rejected: %v", err)
	}
	if _, err = s.Reserve(ctx, b, "siliconflow", "CNY", 7, 100, 100); !errors.Is(err, store.ErrBudget) {
		t.Fatalf("admitted another call after the recorded overrun: %v", err)
	}
}
