package funding

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/ai"
)

func TestUsageMicros(t *testing.T) {
	for _, tc := range []struct {
		name, currency string
		usage          *ai.Usage
		want           int64
		unknown, large bool
	}{
		{name: "CNY rounds combined total, not each line", currency: "CNY", usage: &ai.Usage{PromptTokens: 1, CompletionTokens: 1}, want: 1},
		{name: "CNY rounds up remainder", currency: "CNY", usage: &ai.Usage{PromptTokens: 2, CompletionTokens: 2}, want: 2},
		{name: "CNY exact, all prompt tokens uncached", currency: "CNY", usage: &ai.Usage{PromptTokens: 5, CompletionTokens: 2, Cost: "99"}, want: 2},
		{name: "CNY reported zero", currency: "CNY", usage: &ai.Usage{}, want: 0},
		{name: "CNY product exceeds int64, result fits", currency: "CNY", usage: &ai.Usage{PromptTokens: math.MaxInt64}, want: 1_844_674_407_370_955_162},
		{name: "CNY no estimate for unreported tokens", currency: "CNY", usage: &ai.Usage{PromptTokens: -1, Cost: "9"}, unknown: true},
		{name: "USD submicro", currency: "USD", usage: &ai.Usage{Cost: "0." + strings.Repeat("0", 200) + "1"}, want: 1},
		{name: "USD exact above float rounding threshold", currency: "USD", usage: &ai.Usage{Cost: "1.00000000000000000000001", PromptTokens: -1, CompletionTokens: -1}, want: 1_000_001},
		{name: "USD zero", currency: "USD", usage: &ai.Usage{Cost: "0.000000000"}, want: 0},
		{name: "USD max bigint", currency: "USD", usage: &ai.Usage{Cost: "9223372036854.775807"}, want: math.MaxInt64},
		{name: "USD outside bigint after rounding", currency: "USD", usage: &ai.Usage{Cost: "9223372036854.775807000001"}, large: true},
		{name: "USD cost required even with tokens", currency: "USD", usage: &ai.Usage{PromptTokens: 1, CompletionTokens: 1}, unknown: true},
		{name: "USD negative", currency: "USD", usage: &ai.Usage{Cost: "-0.0000100"}, unknown: true},
		{name: "USD non-decimal", currency: "USD", usage: &ai.Usage{Cost: "1/3"}, unknown: true},
		{name: "nil usage", currency: "USD", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := paidProfile{currency: tc.currency, inputRate: 200_000, outputRate: 500_000}
			actual, err := p.usageMicros(tc.usage)
			var unknown UnknownUsageError
			if actual != tc.want || errors.As(err, &unknown) != tc.unknown || errors.Is(err, errUsageRange) != tc.large || (err != nil && !tc.unknown && !tc.large) {
				t.Fatalf("cost = %d, %v; want %d, unknown=%v, large=%v", actual, err, tc.want, tc.unknown, tc.large)
			}
		})
	}
}
