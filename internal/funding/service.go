// Package funding configures Cave's AI provider and accounts for each paid turn.
package funding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

// Ledger atomically reserves against both budgets and settles known usage.
// Settle records overruns and returns store.ErrBudget after committing them.
// A non-empty reservation ID returned with an error may need reconciliation.
type Ledger interface {
	Reserve(ctx context.Context, userID, profile, currency string, units, userCap, eventCap int64) (string, error)
	Settle(ctx context.Context, reservationID string, actualUnits int64) error
}

var _ Ledger = (*store.Store)(nil)

// Service is safe to share across requests. Its zero value has no default provider.
type Service struct {
	paid *paidProfile
	demo bool
}

type paidProfile struct {
	upstream                   ai.Provider
	ledger                     Ledger
	log                        *slog.Logger
	name, currency             string
	reserve, userCap, eventCap int64
	inputRate, outputRate      int64
}

const (
	maxTokens = 32_768
	maxMicros = 10_000_000_000

	siliconFlowMessages = "https://api.siliconflow.cn/v1/messages"
	siliconFlowChat     = "https://api.siliconflow.cn/v1/chat/completions"
	openRouterChat      = "https://openrouter.ai/api/v1/chat/completions"
)

var (
	modelID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,255}$`)
	upstreamSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)*$`)
	apiKey       = regexp.MustCompile(`^[!-~]+$`)
)

// FromEnv reads server configuration once. A nil getter is equivalent to an
// empty environment. An invalid paid profile returns an error, never a paid service.
func FromEnv(get func(string) string, ledger Ledger, log *slog.Logger) (Service, error) {
	if get == nil {
		return Service{}, nil
	}
	name := get("CAVE_AI_PROVIDER")
	switch name {
	case "", "off":
		return Service{}, nil
	case "fake":
		return Service{demo: true}, nil
	case "siliconflow", "openrouter":
	default:
		return Service{}, errors.New("CAVE_AI_PROVIDER must be off, fake, siliconflow, or openrouter")
	}
	if get("CAVE_AI_VERIFIED_LIMITS") != "true" {
		return Service{}, errors.New("paid AI requires CAVE_AI_VERIFIED_LIMITS=true after operator verification")
	}
	if nilLedger(ledger) {
		return Service{}, errors.New("paid AI requires a budget ledger")
	}
	if log == nil {
		log = slog.Default()
	}
	p := paidProfile{name: name, ledger: ledger, log: log}
	h := ai.HTTPProvider{Model: get("CAVE_AI_MODEL")}
	if !modelID.MatchString(h.Model) || (name == "openrouter" && strings.HasPrefix(strings.ToLower(h.Model), "openrouter/")) {
		return Service{}, errors.New("CAVE_AI_MODEL must be a concrete model ID (no routing selectors or variants)")
	}
	tokens, err := positiveEnv(get, "CAVE_AI_MAX_TOKENS", maxTokens)
	if err != nil {
		return Service{}, err
	}
	h.MaxTokens = int(tokens)
	for _, setting := range []struct {
		key string
		dst *int64
	}{
		{"CAVE_AI_RESERVE_MICROS", &p.reserve},
		{"CAVE_AI_USER_CAP_MICROS", &p.userCap},
		{"CAVE_AI_EVENT_CAP_MICROS", &p.eventCap},
	} {
		if *setting.dst, err = positiveEnv(get, setting.key, maxMicros); err != nil {
			return Service{}, err
		}
	}
	if p.reserve > p.userCap || p.userCap > p.eventCap {
		return Service{}, errors.New("CAVE_AI_RESERVE_MICROS must not exceed CAVE_AI_USER_CAP_MICROS, which must not exceed CAVE_AI_EVENT_CAP_MICROS")
	}
	var keyName string
	switch name {
	case "siliconflow":
		keyName, p.currency = "SILICONFLOW_API_KEY", "CNY"
		switch get("CAVE_AI_PROTOCOL") {
		case "", "messages":
			h.Protocol, h.URL = "messages", siliconFlowMessages
		case "chat":
			h.Protocol, h.URL = "chat", siliconFlowChat
		default:
			return Service{}, errors.New("CAVE_AI_PROTOCOL for SiliconFlow must be messages or chat")
		}
		if p.inputRate, err = positiveEnv(get, "CAVE_AI_INPUT_MICROS_PER_MILLION", maxMicros); err != nil {
			return Service{}, err
		}
		if p.outputRate, err = positiveEnv(get, "CAVE_AI_OUTPUT_MICROS_PER_MILLION", maxMicros); err != nil {
			return Service{}, err
		}
		minReserve := (tokens*p.outputRate + microsPerUnit - 1) / microsPerUnit
		if p.reserve < minReserve {
			return Service{}, errors.New("CAVE_AI_RESERVE_MICROS must cover at least CAVE_AI_MAX_TOKENS at the configured output rate")
		}
	case "openrouter":
		keyName, p.currency = "OPENROUTER_API_KEY", "USD"
		if protocol := get("CAVE_AI_PROTOCOL"); protocol != "" && protocol != "openrouter" {
			return Service{}, errors.New("CAVE_AI_PROTOCOL for OpenRouter is fixed to openrouter")
		}
		h.Protocol, h.URL = "openrouter", openRouterChat
		h.OpenRouterUpstream = get("CAVE_AI_OPENROUTER_UPSTREAM")
		if len(h.OpenRouterUpstream) > 128 || !upstreamSlug.MatchString(h.OpenRouterUpstream) {
			return Service{}, errors.New("CAVE_AI_OPENROUTER_UPSTREAM must be one pinned upstream slug")
		}
	}
	h.Key = get(keyName)
	if len(h.Key) > 4096 || !apiKey.MatchString(h.Key) {
		return Service{}, fmt.Errorf("%s must be a non-empty API key without spaces or control characters", keyName)
	}
	p.upstream = h
	return Service{paid: &p}, nil
}

// Provider binds paid reservations to the authenticated Cave user's ID.
func (s Service) Provider(userID string) ai.Provider {
	if s.paid != nil {
		return fundedProvider{paidProfile: s.paid, userID: userID}
	}
	if s.demo {
		return ai.Fake{}
	}
	return nil
}

// Profile returns the non-secret profile name, suitable for startup logs.
func (s Service) Profile() string {
	if s.paid != nil {
		return s.paid.name
	}
	if s.demo {
		return "fake"
	}
	return "off"
}

func positiveEnv(get func(string) string, key string, max int64) (int64, error) {
	raw := get(key)
	n, err := strconv.ParseUint(raw, 10, 63)
	if err != nil || n == 0 || n > uint64(max) {
		return 0, fmt.Errorf("%s must be an integer in [1, %d]", key, max)
	}
	return int64(n), nil
}

func nilLedger(l Ledger) bool {
	if l == nil {
		return true
	}
	v := reflect.ValueOf(l)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
