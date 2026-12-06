# Cave · Hacker House MVP

Cave is a Go and PostgreSQL app with server-rendered HTML and Alpine.js. Participants publish project posts immediately and can use AI to edit browser code in their own page drafts. An admin reviews a pinned revision before shared-page changes go live. No Node server, Svelte build, or running Nous daemon is needed.

## Run locally

```sh
docker compose up --build -d --wait
```

On systems using Podman, use `podman compose` with its Compose provider and a running rootless Podman socket. The same Compose file works with either CLI.

- Cave: `http://localhost:8080`
- Mailpit (test inbox): `http://localhost:8025`
- Generated pages: `http://127.0.0.1:8081` — keep the distinct hostname so it cannot receive Cave’s login cookie.

Sign in with any test email by opening its link in Mailpit. `admin@cave.test` is the default reviewer; it also signs in by email. Admin grants seeded at startup are additive. Sign-in opens your private homepage with AI chat ready in the bottom-right corner. Use **Links → Hacker House** to reach the shared board. After connecting an AI credential, try `Add an introduction` in your homepage chat, or start a chat in the Hacker House editor to edit a shared draft. To try the workflow without a key, explicitly start Compose with `CAVE_AI_PROVIDER=fake`. Demo mode returns canned replies and adds the prompt to the draft HTML; it is not a real model.

On **My homepage → AI settings**, paste just `tokens.access_token` from your local `~/.codex/auth.json` into **Codex OAuth access token**. Do not paste the whole file or a refresh token. For API billing instead, use the separate **OpenAI API key** field. Either credential lets chat edit private and shared drafts; shared edits still need admin approval. Only one credential is active per Cave sign-in, and Cave does not silently fall back if OpenAI rejects it.

Only paste a token into a Cave instance you trust. Cave keeps credentials in server memory, not in the database or chat history. It does not refresh Codex tokens. Paste a fresh token after expiry, sign-out, or restart. Do not capture credential form bodies in proxies or observability tools.

To run a second branch alongside this one, give it distinct ports and a separate Compose project name:

```sh
CAVE_APP_PORT=8180 CAVE_PREVIEW_PORT=8181 CAVE_MAILPIT_PORT=8125 \
  docker compose -p cave-other up --build -d --wait
```

## Verify

```sh
go test -race ./...
go vet ./...
CAVE_PREVIEW_BROWSER=chromium go test ./internal/preview -run TestBrowserScripts -count=1
./scripts/smoke.py
```

The smoke script requires Python 3 and a local Compose stack started with `CAVE_AI_PROVIDER=fake`. It creates test accounts and publishes a test revision, so use it only with a disposable local database. It checks magic-link replay, project ownership and moderation, chat and personal-page isolation, streamed preview updates, exact-revision approval, and rejection of stale approvals. `TestFundingPostgreSQL` runs against an isolated schema in a disposable database when `CAVE_TEST_DATABASE_URL` is set.

## Boundaries and deployment

- Trusted handlers and the preview listener share a binary, not a web origin. Route separate hostnames to the two listeners. In production put both behind TLS, set `CAVE_APP_URL` and `CAVE_PREVIEW_URL` to their public origins, provide a random 32-byte hex `CAVE_PREVIEW_KEY`, and replace the test inbox with an SMTP relay (`CAVE_SMTP_ADDR`, `CAVE_MAIL_FROM`, `CAVE_SMTP_STARTTLS=true`, optional `CAVE_SMTP_USER` and `CAVE_SMTP_PASSWORD`). The app binds `CAVE_APP_ADDR` and `CAVE_PREVIEW_ADDR` and connects using `CAVE_DATABASE_URL`. Do not log login or preview grant URLs. See [preview constraints](internal/preview/README.md).
- Draft tools borrow the Nous tool contract, exact-match editing, and turn-loop design. They operate only on the authorized revision’s file map. User code is static HTML/CSS/JS, uses relative asset URLs, and is never executed by Go. Chat stores user-facing messages; tool traces are not retained between runs.
- Review uses a saved revision and rejects stale approvals. There is no automatic merge: an author can inspect and restart a stale draft from the latest published revision, then reapply edits. App review is independent of developer Git branches.
- SiliconFlow CN (Messages or Chat Completions) and optional OpenRouter are implemented behind the same runner. Compose has no default model; users bring their own credential unless demo mode is explicitly enabled. See [paid-provider configuration](internal/funding/README.md) before enabling real traffic; fixture tests do not prove live model or billing compatibility.
