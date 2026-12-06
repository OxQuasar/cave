package funding

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

type testRow struct {
	id, user, profile, currency string
	reserved, actual            int64
	settled                     bool
}

type testLedger struct {
	mu               sync.Mutex
	rows             []testRow
	trace            []string
	reserveErr       error
	reserveAttemptID string
	settleErr        error
	afterReserve     func()
	beforeSettle     func(context.Context)
}

func (l *testLedger) Reserve(_ context.Context, user, profile, currency string, units, userCap, eventCap int64) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trace = append(l.trace, "reserve")
	if l.reserveErr != nil {
		return l.reserveAttemptID, l.reserveErr
	}
	var used, event int64
	for _, row := range l.rows {
		amount := row.reserved
		if row.settled {
			amount = row.actual
		}
		if row.user == user {
			used += amount
		}
		event += amount
	}
	if used+units > userCap || event+units > eventCap {
		return "", store.ErrBudget
	}
	id := fmt.Sprintf("reservation-%d", len(l.rows)+1)
	l.rows = append(l.rows, testRow{id: id, user: user, profile: profile, currency: currency, reserved: units})
	if l.afterReserve != nil {
		l.afterReserve()
	}
	return id, nil
}

func (l *testLedger) Settle(ctx context.Context, id string, actual int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trace = append(l.trace, "settle")
	if l.beforeSettle != nil {
		l.beforeSettle(ctx)
	}
	if l.settleErr != nil {
		return l.settleErr
	}
	for i := range l.rows {
		if row := &l.rows[i]; row.id == id && !row.settled {
			row.actual, row.settled = actual, true
			if actual > row.reserved {
				return store.ErrBudget
			}
			return nil
		}
	}
	return errors.New("unexpected reservation ID or second settlement")
}

func (l *testLedger) record(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trace = append(l.trace, s)
}

type providerFunc func(context.Context, []ai.Message, func(string) error) (ai.Turn, error)

func (f providerFunc) Turn(ctx context.Context, h []ai.Message, out func(string) error) (ai.Turn, error) {
	return f(ctx, h, out)
}

func testService(l Ledger, p ai.Provider) Service {
	return Service{paid: &paidProfile{
		ledger: l, upstream: p, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		name: "openrouter", currency: "USD", reserve: 10, userCap: 40, eventCap: 100,
	}}
}

func applyTurn(usage *ai.Usage) ai.Turn {
	return ai.Turn{Usage: usage, Calls: []ai.ToolCall{{ID: "apply-1", Name: "apply",
		Input: []byte(`{"changes":[{"op":"write","path":"index.html","content":"new"}]}`),
	}}}
}

func TestRunBudgetsEachTurn(t *testing.T) {
	for _, allowFollowup := range []bool{true, false} {
		t.Run(fmt.Sprintf("followup-allowed=%t", allowFollowup), func(t *testing.T) {
			l := new(testLedger)
			var requests int
			svc := testService(l, providerFunc(func(_ context.Context, h []ai.Message, out func(string) error) (ai.Turn, error) {
				l.record("upstream")
				requests++
				if requests == 1 {
					return applyTurn(&ai.Usage{Cost: "0.00000101"}), nil
				}
				last := h[len(h)-1]
				if last.Role != "tool" || last.ToolCallID != "apply-1" || last.Content != `{"ok":true}` {
					t.Fatalf("tool result not replayed: %+v", last)
				}
				return ai.Turn{Text: "done", Usage: &ai.Usage{Cost: "0.000001"}}, out("done")
			}))
			if !allowFollowup {
				svc.paid.userCap = 11 // After spending 2, fewer than 10 micros remain.
			}
			files := map[string]string{"index.html": "old"}
			var streamed string
			text, err := ai.Run(context.Background(), svc.Provider("cave-user"), []ai.Message{{Role: "user", Content: "edit"}}, files, func(files map[string]string) error {
				l.record("commit")
				if files["index.html"] != "new" {
					t.Fatalf("unexpected draft: %+v", files)
				}
				return nil
			}, func(s string) error { streamed += s; return nil })
			wantTrace := []string{"reserve", "upstream", "settle", "commit", "reserve"}
			if allowFollowup {
				wantTrace = append(wantTrace, "upstream", "settle")
				if err != nil || text != "done" || streamed != text || requests != 2 || len(l.rows) != 2 || l.rows[1].actual != 1 {
					t.Fatalf("follow-up failed: text=%q, stream=%q, requests=%d, err=%v, ledger=%+v", text, streamed, requests, err, l.rows)
				}
			} else if !errors.Is(err, store.ErrBudget) || requests != 1 || len(l.rows) != 1 || streamed != "" {
				t.Fatalf("follow-up was not denied: requests=%d, err=%v, ledger=%+v", requests, err, l.rows)
			}
			row := l.rows[0]
			if !reflect.DeepEqual(l.trace, wantTrace) || row.user != "cave-user" || row.profile != "openrouter" || row.currency != "USD" || !row.settled || row.actual != 2 {
				t.Fatalf("trace=%v, want %v; first reservation=%+v", l.trace, wantTrace, row)
			}
		})
	}
}

func TestRunStopsBeforeToolsOnAccountingFailure(t *testing.T) {
	fixtureErr := errors.New("private fixture error")
	for _, tc := range []struct {
		name                         string
		usage                        *ai.Usage
		settleErr, upstreamErr, want error
		unknown, settled             bool
		actual                       int64
		logContains                  string
	}{
		{name: "unknown", unknown: true, logContains: "reconcile held reservation"},
		{name: "exact cost absent", usage: &ai.Usage{PromptTokens: 5, CompletionTokens: 5}, unknown: true, logContains: "reconcile held reservation"},
		{name: "rounding crosses reservation", usage: &ai.Usage{Cost: "0.00001000001"}, want: store.ErrBudget, settled: true, actual: 11, logContains: "exceeded its reservation"},
		{name: "actual cannot fit the ledger", usage: &ai.Usage{Cost: "99999999999999999999"}, want: store.ErrBudget, unknown: true, logContains: "exceeded reservation and ledger range"},
		{name: "settlement uncertainty", usage: &ai.Usage{Cost: "0.000003"}, settleErr: fixtureErr, want: fixtureErr, logContains: "settlement could not be confirmed"},
		{name: "upstream fails with known usage", usage: &ai.Usage{Cost: "0.000003"}, upstreamErr: fixtureErr, want: fixtureErr, settled: true, actual: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &testLedger{settleErr: tc.settleErr}
			var log bytes.Buffer
			svc := testService(l, providerFunc(func(context.Context, []ai.Message, func(string) error) (ai.Turn, error) {
				return applyTurn(tc.usage), tc.upstreamErr
			}))
			svc.paid.log = slog.New(slog.NewTextHandler(&log, nil))
			_, err := ai.Run(context.Background(), svc.Provider("private user"), []ai.Message{{Role: "user", Content: "private prompt"}}, nil, func(map[string]string) error {
				t.Fatal("accounting failure allowed a tool commit")
				return nil
			}, nil)
			var unknown UnknownUsageError
			if err == nil || errors.As(err, &unknown) != tc.unknown || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(l.rows) != 1 || l.rows[0].settled != tc.settled || l.rows[0].actual != tc.actual {
				t.Fatalf("unexpected ledger: %+v", l.rows)
			}
			if tc.logContains != "" && (!strings.Contains(log.String(), tc.logContains) || !strings.Contains(log.String(), "reservation-1")) || strings.Contains(log.String(), "private") {
				t.Fatalf("wrong accounting log: %q", log.String())
			}
		})
	}
}

func TestReserveCommitUncertainNeverCallsUpstream(t *testing.T) {
	commitErr := errors.New("private commit error")
	l := &testLedger{reserveErr: commitErr, reserveAttemptID: "ambiguous-id"}
	svc := testService(l, providerFunc(func(context.Context, []ai.Message, func(string) error) (ai.Turn, error) {
		t.Fatal("upstream called after unconfirmed reservation")
		return ai.Turn{}, nil
	}))
	var log bytes.Buffer
	svc.paid.log = slog.New(slog.NewTextHandler(&log, nil))
	_, err := svc.Provider("user").Turn(context.Background(), nil, nil)
	if !errors.Is(err, commitErr) || !reflect.DeepEqual(l.trace, []string{"reserve"}) ||
		!strings.Contains(log.String(), "ambiguous-id") || strings.Contains(log.String(), "private") {
		t.Fatalf("error=%v, trace=%v, log=%q", err, l.trace, log.String())
	}
}

func TestCanceledTurnSettlement(t *testing.T) {
	type marker struct{}
	for _, when := range []string{"before reserve", "after reserve", "upstream known", "upstream unknown"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), marker{}, "value"))
			defer cancel()
			l := &testLedger{beforeSettle: func(ctx context.Context) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > settlementTimeout || ctx.Err() != nil || ctx.Value(marker{}) != "value" {
					t.Errorf("settlement did not receive a detached, bounded context; deadline=%v, err=%v", deadline, ctx.Err())
				}
			}}
			svc := testService(l, providerFunc(func(ctx context.Context, _ []ai.Message, _ func(string) error) (ai.Turn, error) {
				l.record("upstream")
				cancel()
				if when == "upstream known" {
					return applyTurn(&ai.Usage{Cost: "0.000003"}), ctx.Err()
				}
				return applyTurn(nil), ctx.Err()
			}))
			var trace []string
			var wantActual int64
			var wantSettled bool
			switch when {
			case "before reserve":
				cancel()
			case "after reserve":
				l.afterReserve = cancel
				trace, wantSettled = []string{"reserve", "settle"}, true
			case "upstream known":
				trace, wantSettled, wantActual = []string{"reserve", "upstream", "settle"}, true, 3
			case "upstream unknown":
				trace = []string{"reserve", "upstream"}
			}
			out, err := svc.Provider("user").Turn(ctx, nil, nil)
			var unknown UnknownUsageError
			if !errors.Is(err, context.Canceled) || len(out.Calls) != 0 || out.Text != "" || !reflect.DeepEqual(l.trace, trace) ||
				errors.As(err, &unknown) != (when == "upstream unknown") {
				t.Fatalf("turn=%+v, error=%v, trace=%v; expected %v", out, err, l.trace, trace)
			}
			if when != "before reserve" && (len(l.rows) != 1 || l.rows[0].settled != wantSettled || l.rows[0].actual != wantActual) {
				t.Fatalf("wrong settlement after cancellation: %+v", l.rows)
			}
		})
	}
}

func TestConcurrentTurnsDoNotReuseReservedAllowance(t *testing.T) {
	for _, eventLimited := range []bool{false, true} {
		t.Run(fmt.Sprintf("event-limited=%t", eventLimited), func(t *testing.T) {
			const attempts = 8
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			l := new(testLedger)
			entered, release := make(chan struct{}, attempts), make(chan struct{})
			svc := testService(l, providerFunc(func(ctx context.Context, _ []ai.Message, _ func(string) error) (ai.Turn, error) {
				entered <- struct{}{}
				select {
				case <-release:
					return ai.Turn{Usage: &ai.Usage{Cost: "0.000003"}}, nil
				case <-ctx.Done():
					return ai.Turn{}, ctx.Err()
				}
			}))
			svc.paid.userCap = svc.paid.reserve
			if eventLimited {
				svc.paid.eventCap = svc.paid.reserve
			}
			start, results := make(chan struct{}), make(chan error, attempts)
			for i := range attempts {
				user := "same-user"
				if eventLimited {
					user = fmt.Sprintf("user-%d", i)
				}
				go func() {
					<-start
					_, err := svc.Provider(user).Turn(ctx, nil, nil)
					results <- err
				}()
			}
			close(start)
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("no turn reached upstream")
			}
			for range attempts - 1 {
				select {
				case err := <-results:
					if !errors.Is(err, store.ErrBudget) {
						t.Fatalf("contending turn was not denied: %v", err)
					}
				case <-entered:
					t.Fatal("second turn entered upstream while first reservation was held")
				case <-ctx.Done():
					t.Fatal("contending turn did not return")
				}
			}
			close(release)
			if err := <-results; err != nil || len(l.rows) != 1 || !l.rows[0].settled || l.rows[0].actual != 3 {
				t.Fatalf("winning turn did not settle: %v, %+v", err, l.rows)
			}
		})
	}
}
