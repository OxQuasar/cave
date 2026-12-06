package funding

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

func paidEnv(profile string) map[string]string {
	return map[string]string{
		"CAVE_AI_PROVIDER":                  profile,
		"CAVE_AI_VERIFIED_LIMITS":           "true",
		"CAVE_AI_MODEL":                     "fixture/model",
		"CAVE_AI_MAX_TOKENS":                "100",
		"CAVE_AI_RESERVE_MICROS":            "200",
		"CAVE_AI_USER_CAP_MICROS":           "400",
		"CAVE_AI_EVENT_CAP_MICROS":          "1000",
		"CAVE_AI_INPUT_MICROS_PER_MILLION":  "600000",
		"CAVE_AI_OUTPUT_MICROS_PER_MILLION": "1200000",
		"CAVE_AI_OPENROUTER_UPSTREAM":       "fixture/region",
		"OPENROUTER_API_KEY":                "fixture-router-key",
		"SILICONFLOW_API_KEY":               "fixture-silicon-key",
	}
}

func TestFromEnvUnfundedProfiles(t *testing.T) {
	for _, profile := range []string{"", "off", "fake"} {
		svc, err := FromEnv(func(key string) string {
			if key != "CAVE_AI_PROVIDER" {
				t.Fatalf("%q profile tried to read %s", profile, key)
			}
			return profile
		}, nil, nil)
		provider := svc.Provider("user")
		if profile == "fake" {
			if _, ok := provider.(ai.Fake); err != nil || !ok || svc.Profile() != "fake" {
				t.Fatalf("not an unmetered demo: %q, %v", svc.Profile(), err)
			}
		} else if err != nil || provider != nil || svc.Profile() != "off" {
			t.Fatalf("profile %q should not have a default provider: %q, %v", profile, svc.Profile(), err)
		}
	}
}

func TestFromEnvPaidProfiles(t *testing.T) {
	for _, tc := range []struct{ name, envProtocol, wire, url, key, currency, upstream string }{
		{"siliconflow", "", "messages", "https://api.siliconflow.cn/v1/messages", "fixture-silicon-key", "CNY", ""},
		{"siliconflow", "chat", "chat", "https://api.siliconflow.cn/v1/chat/completions", "fixture-silicon-key", "CNY", ""},
		{"openrouter", "", "openrouter", "https://openrouter.ai/api/v1/chat/completions", "fixture-router-key", "USD", "fixture/region"},
		{"openrouter", "openrouter", "openrouter", "https://openrouter.ai/api/v1/chat/completions", "fixture-router-key", "USD", "fixture/region"},
	} {
		t.Run(tc.name+"/"+tc.envProtocol, func(t *testing.T) {
			env := paidEnv(tc.name)
			env["CAVE_AI_PROTOCOL"] = tc.envProtocol
			ledger := new(testLedger)
			svc, err := FromEnv(func(key string) string { return env[key] }, ledger, nil)
			if err != nil {
				t.Fatal(err)
			}
			funded := svc.Provider("caller").(fundedProvider)
			got := funded.upstream.(ai.HTTPProvider)
			if svc.Profile() != tc.name || funded.userID != "caller" || funded.ledger != ledger || funded.currency != tc.currency ||
				got.Protocol != tc.wire || got.URL != tc.url || got.Key != tc.key || got.OpenRouterUpstream != tc.upstream ||
				got.MaxTokens != 100 || got.Model != "fixture/model" || funded.reserve != 200 || funded.userCap != 400 || funded.eventCap != 1000 {
				t.Fatal("wrong profile wiring")
			}
		})
	}
}

func TestFromEnvRejectsInvalidPaidConfig(t *testing.T) {
	for _, tc := range []struct{ name, key, value, want string }{
		{"siliconflow", "CAVE_AI_PROVIDER", "other", "CAVE_AI_PROVIDER"},
		{"siliconflow", "CAVE_AI_VERIFIED_LIMITS", "", "CAVE_AI_VERIFIED_LIMITS"},
		{"openrouter", "CAVE_AI_VERIFIED_LIMITS", "TRUE", "CAVE_AI_VERIFIED_LIMITS"},
		{"siliconflow", "CAVE_AI_MODEL", "", "CAVE_AI_MODEL"},
		{"openrouter", "CAVE_AI_MODEL", "openrouter/auto", "CAVE_AI_MODEL"},
		{"openrouter", "CAVE_AI_MODEL", "fixture/model:variant", "CAVE_AI_MODEL"},
		{"siliconflow", "SILICONFLOW_API_KEY", "", "SILICONFLOW_API_KEY"},
		{"openrouter", "OPENROUTER_API_KEY", "sensitive\r\nx", "OPENROUTER_API_KEY"},
		{"openrouter", "OPENROUTER_API_KEY", "", "OPENROUTER_API_KEY"},
		{"openrouter", "CAVE_AI_PROTOCOL", "chat", "CAVE_AI_PROTOCOL"},
		{"siliconflow", "CAVE_AI_PROTOCOL", "openrouter", "CAVE_AI_PROTOCOL"},
		{"openrouter", "CAVE_AI_OPENROUTER_UPSTREAM", "", "CAVE_AI_OPENROUTER_UPSTREAM"},
		{"openrouter", "CAVE_AI_OPENROUTER_UPSTREAM", "fixture,other", "CAVE_AI_OPENROUTER_UPSTREAM"},
		{"openrouter", "CAVE_AI_OPENROUTER_UPSTREAM", "fixture/*", "CAVE_AI_OPENROUTER_UPSTREAM"},
		{"siliconflow", "CAVE_AI_MAX_TOKENS", "32769", "CAVE_AI_MAX_TOKENS"},
		{"siliconflow", "CAVE_AI_RESERVE_MICROS", "0", "CAVE_AI_RESERVE_MICROS"},
		{"siliconflow", "CAVE_AI_RESERVE_MICROS", "119", "output rate"},
		{"siliconflow", "CAVE_AI_USER_CAP_MICROS", "199", "CAVE_AI_USER_CAP_MICROS"},
		{"siliconflow", "CAVE_AI_EVENT_CAP_MICROS", "399", "CAVE_AI_EVENT_CAP_MICROS"},
		{"openrouter", "CAVE_AI_USER_CAP_MICROS", "-1", "CAVE_AI_USER_CAP_MICROS"},
		{"openrouter", "CAVE_AI_EVENT_CAP_MICROS", "10000000001", "CAVE_AI_EVENT_CAP_MICROS"},
		{"siliconflow", "CAVE_AI_INPUT_MICROS_PER_MILLION", "", "CAVE_AI_INPUT_MICROS_PER_MILLION"},
		{"siliconflow", "CAVE_AI_OUTPUT_MICROS_PER_MILLION", "1.5", "CAVE_AI_OUTPUT_MICROS_PER_MILLION"},
	} {
		t.Run(tc.name+"/"+tc.key+"/"+tc.value, func(t *testing.T) {
			env := paidEnv(tc.name)
			env[tc.key] = tc.value
			svc, err := FromEnv(func(key string) string { return env[key] }, new(testLedger), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sensitive") || svc.paid != nil {
				t.Fatalf("want safe configuration error mentioning %s; got %v", tc.want, err)
			}
		})
	}
	env := paidEnv("openrouter")
	for _, ledger := range []Ledger{nil, (*store.Store)(nil)} {
		if _, err := FromEnv(func(key string) string { return env[key] }, ledger, nil); err == nil {
			t.Fatal("paid profile accepted a nil ledger")
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenRouterExactWireCost(t *testing.T) {
	env := paidEnv("openrouter")
	ledger := new(testLedger)
	svc, err := FromEnv(func(key string) string { return env[key] }, ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := svc.paid.upstream.(ai.HTTPProvider)
	h.Client = &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		var body struct {
			Provider struct {
				Only           []string `json:"only"`
				AllowFallbacks *bool    `json:"allow_fallbacks"`
			} `json:"provider"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Provider.Only) != 1 || body.Provider.Only[0] != "fixture/region" || body.Provider.AllowFallbacks == nil || *body.Provider.AllowFallbacks {
			t.Fatalf("not pinned: %+v", body.Provider)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`data: {"choices":[{"delta":{"content":"Done"},"finish_reason":"stop"}],"usage":{"cost":5.00000000000000000000001e-6}}

data: [DONE]

`))}, nil
	})}
	svc.paid.upstream = h
	var streamed string
	turn, err := svc.Provider("user").Turn(context.Background(), []ai.Message{{Role: "user", Content: "edit"}}, func(s string) error {
		streamed += s
		return nil
	})
	if err != nil || turn.Text != "Done" || streamed != turn.Text {
		t.Fatalf("turn=%+v, err=%v, stream=%q", turn, err, streamed)
	}
	rows := ledger.rows
	if len(rows) != 1 || rows[0].currency != "USD" || rows[0].actual != 6 || !rows[0].settled {
		t.Fatalf("wrong USD settlement: %+v", rows)
	}
}
