package funding

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

const settlementTimeout = 5 * time.Second

var errOverrun = fmt.Errorf("AI actual usage exceeds its reservation: %w", store.ErrBudget)

type fundedProvider struct {
	*paidProfile
	userID string
}

var _ ai.Provider = fundedProvider{}

func (p fundedProvider) Turn(ctx context.Context, messages []ai.Message, onText func(string) error) (ai.Turn, error) {
	if err := ctx.Err(); err != nil {
		return ai.Turn{}, err
	}
	if strings.TrimSpace(p.userID) == "" {
		return ai.Turn{}, errors.New("paid AI requires an authenticated user ID")
	}
	id, err := p.ledger.Reserve(ctx, p.userID, p.name, p.currency, p.reserve, p.userCap, p.eventCap)
	if err != nil {
		if id != "" {
			p.log.Error("AI budget reservation commit uncertain; no provider call made; reconcile reservation", "profile", p.name, "reservation_id", id)
		}
		return ai.Turn{}, fmt.Errorf("reserve AI budget: %w", err)
	}
	if id == "" {
		return ai.Turn{}, errors.New("AI budget ledger returned an empty reservation ID")
	}
	if err := ctx.Err(); err != nil {
		// We have not invoked the provider, so zero is provable in this case.
		return ai.Turn{}, errors.Join(err, p.settle(ctx, id, 0))
	}

	turn, upstreamErr := p.upstream.Turn(ctx, messages, onText)
	failed := ai.Turn{Usage: turn.Usage} // Never release tools from a failed turn.
	actual, err := p.usageMicros(turn.Usage)
	if err != nil {
		if errors.Is(err, errUsageRange) {
			p.log.Error("AI usage exceeded reservation and ledger range; reconcile reservation", "profile", p.name, "currency", p.currency, "reservation_id", id, "reserved_micros", p.reserve)
			return failed, errors.Join(UnknownUsageError{}, errOverrun, upstreamErr, ctx.Err())
		}
		p.log.Warn("AI usage unknown; reconcile held reservation", "profile", p.name, "currency", p.currency, "reservation_id", id, "reserved_micros", p.reserve)
		return failed, errors.Join(err, upstreamErr, ctx.Err())
	}
	settleErr := p.settle(ctx, id, actual)
	if err := errors.Join(upstreamErr, settleErr, ctx.Err()); err != nil {
		return failed, err
	}
	return turn, nil
}

func (p fundedProvider) settle(ctx context.Context, id string, actual int64) error {
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settlementTimeout)
	err := p.ledger.Settle(settleCtx, id, actual)
	cancel()
	var overrun error
	if actual > p.reserve {
		p.log.Error("AI usage exceeded its reservation", "profile", p.name, "currency", p.currency, "reservation_id", id, "reserved_micros", p.reserve, "actual_micros", actual)
		overrun = errOverrun
	}
	if err != nil && !(overrun != nil && errors.Is(err, store.ErrBudget)) {
		p.log.Error("AI budget settlement could not be confirmed; reconcile reservation", "profile", p.name, "currency", p.currency, "reservation_id", id, "actual_micros", actual)
		return errors.Join(overrun, fmt.Errorf("settle AI budget: %w", err))
	}
	return overrun
}
