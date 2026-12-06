package funding

import (
	"errors"
	"math/big"
	"regexp"

	"github.com/OxQuasar/cave/internal/ai"
)

const microsPerUnit = 1_000_000

var (
	decimalCost   = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	errUsageRange = errors.New("AI usage exceeds the ledger integer range")
)

// UnknownUsageError means the turn did not yield settleable usage. Its full
// reservation remains charged against the caps pending operator reconciliation.
type UnknownUsageError struct{}

func (UnknownUsageError) Error() string {
	return "AI usage is unavailable or unrepresentable; reservation held for reconciliation"
}

func (p *paidProfile) usageMicros(usage *ai.Usage) (int64, error) {
	if usage == nil {
		return 0, UnknownUsageError{}
	}
	switch p.currency {
	case "CNY":
		if usage.PromptTokens < 0 || usage.CompletionTokens < 0 {
			return 0, UnknownUsageError{}
		}
		// The codec exposes no cache split. Charge the entire reported prompt
		// at the configured uncached input rate; never assume a discount.
		var n, output big.Int
		n.Mul(big.NewInt(usage.PromptTokens), big.NewInt(p.inputRate))
		output.Mul(big.NewInt(usage.CompletionTokens), big.NewInt(p.outputRate))
		n.Add(&n, &output)
		return ceilInt64(&n, big.NewInt(microsPerUnit))
	case "USD":
		// ai normalizes the provider's JSON numeric cost to a plain decimal.
		// No token estimate or float conversion substitutes for that value.
		if len(usage.Cost) > 256 || !decimalCost.MatchString(usage.Cost) {
			return 0, UnknownUsageError{}
		}
		cost, ok := new(big.Rat).SetString(usage.Cost)
		if !ok {
			return 0, UnknownUsageError{}
		}
		cost.Mul(cost, big.NewRat(microsPerUnit, 1))
		return ceilInt64(cost.Num(), cost.Denom())
	default:
		return 0, UnknownUsageError{}
	}
}

func ceilInt64(n, d *big.Int) (int64, error) {
	var q, rem big.Int
	q.QuoRem(n, d, &rem)
	if rem.Sign() > 0 {
		q.Add(&q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, errUsageRange
	}
	return q.Int64(), nil
}
