# Cave funding

`FromEnv(os.Getenv, ledger, logger)` loads one process-wide profile. Treat a configuration error as a startup error. Pass `service.Provider(authenticatedUserID)` to the normal AI runner for either response mode; no separate budget call is needed. A nil environment getter leaves the default provider off. Only paid profiles require a ledger. A nil logger uses `slog.Default()`.

| Environment | Meaning |
| --- | --- |
| `CAVE_AI_PROVIDER` | Unset or `off` requires the user’s own AI credential. Explicit `fake` enables the deterministic demo with no key, network, or ledger access. Paid profiles are `siliconflow` and `openrouter`; no automatic provider fallback. |
| `CAVE_AI_VERIFIED_LIMITS` | Paid requires exactly `true`. This is an operator attestation, not an automatic verification. |
| `CAVE_AI_MODEL` | Required concrete model ID for paid (1–256 characters: letters, digits, `.`, `_`, `-`, `/`, starting with a letter or digit). No routing variants; OpenRouter's own routing namespace is not accepted. |
| `CAVE_AI_PROTOCOL` | SiliconFlow: `messages` (default) or `chat`. OpenRouter: unset or `openrouter` (fixed Chat Completions). |
| `SILICONFLOW_API_KEY`, `OPENROUTER_API_KEY` | Only the selected profile's server-side key is read. Keys must be nonempty printable ASCII, with no spaces, at most 4,096 bytes. |
| `CAVE_AI_OPENROUTER_UPSTREAM` | OpenRouter requires exactly one `only` slug (no list or wildcard), with routing fallbacks disabled. Use a full endpoint slug when a base slug can route to multiple endpoints; verify that the slug pins the intended endpoint. |
| `CAVE_AI_MAX_TOKENS` | Paid requires a positive integer up to 32,768. This is the requested output limit, not by itself a guarantee of a billable-token limit. |
| `CAVE_AI_RESERVE_MICROS`, `CAVE_AI_USER_CAP_MICROS`, `CAVE_AI_EVENT_CAP_MICROS` | Paid requires all three, ordered `reserve <= user cap <= event cap`. Each is a positive integer up to 10,000,000,000 in millionths of CNY (SiliconFlow) or USD (OpenRouter). |
| `CAVE_AI_INPUT_MICROS_PER_MILLION`, `CAVE_AI_OUTPUT_MICROS_PER_MILLION` | SiliconFlow requires both positive integers up to 10,000,000,000, in micro-CNY per million tokens. Set the uncached prompt and billable output rates; Cave assumes no rates. |

The HTTPS endpoints are fixed: SiliconFlow CN `/v1/messages` or `/v1/chat/completions` on `api.siliconflow.cn`; OpenRouter `/api/v1/chat/completions` on `openrouter.ai`. No endpoint override is available.

**Before enabling paid traffic**, verify tool calls and follow-ups on the exact model, protocol, and route. Confirm a hard upper bound on the total billable cost of any accepted request, including full prompt/history and tool schemas, reasoning tokens, and any other billed items. Configure a per-turn reservation at least that high and verify the provider's usage fields and prices. The SiliconFlow startup check that the reservation covers `max_tokens` at the output rate is only a lower-bound sanity check; it cannot verify the whole request bound. Leave paid off if reasoning is not reliably disabled or bounded, or usage does not account for all billable tokens.

- **SiliconFlow:** the codec does not expose a cache split. Cave multiplies every reported prompt token by the uncached input rate, adds output cost, and rounds the combined total up to the next whole micro-CNY when fractional. This conservatively assumes no cache discount **if** the normalized prompt count includes all prompt tokens. Verify that property for the selected protocol/model; a separate, omitted cached count is not inferable here.
- **OpenRouter:** Cave uses the exact normalized `usage.cost` decimal in USD and rounds up to whole micro-USD. Token counts alone are insufficient. Explicit zero is valid; missing cost is not zero.

Each `Turn`, including tool follow-ups, reserves before the upstream request. PostgreSQL counts open reservations at the full reserved amount against both caps, serializes cap checks, and pins the event's currency on its first reservation. Known usage is settled even after request cancellation, with a detached five-second timeout. The runner cannot execute tools from an unaccounted or over-budget turn (visible text may already have streamed, and earlier committed turns remain committed).

**Operator reconciliation:** If usage is missing, invalid, or too large for the ledger, the reservation stays open and the run stops with `UnknownUsageError` (detectable with `errors.As`). Use the logged reservation ID to find the held ledger row and reconcile it against provider billing. Leave it open if evidence cannot establish the actual charge; a broken stream or disconnect is not proof of zero. Reservation commit ambiguity and unconfirmed settlement are also logged for review. An in-range overrun is recorded at its full actual cost, stops the run, and blocks further reservations for that provider profile in this event ledger. There is no automatic unpause or budget reset; review the verified limits before any operator-led recovery. Keep credentials and draft content out of reconciliation logs. There is no automatic hold expiry, retry, or release.
