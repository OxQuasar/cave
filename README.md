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

Sign in with any test email by opening its link in Mailpit. `admin@cave.test` is the default reviewer; it also signs in by email. Admin grants seeded at startup are additive. Sign-in opens your private homepage with the preview, local Agent controls and draft chat. Use **Shared pages → Hacker House** to reach the shared board. Try `Add an introduction` in your homepage chat, or open the Hacker House editor and start a chat there to edit the shared draft. **Fake AI** deterministically adds the prompt to the HTML so the entire preview and publication workflow runs without a paid API key. It is a demo fixture, not a real model.

To run a second branch alongside this one, give it distinct ports and a separate Compose project name:

```sh
CAVE_APP_PORT=8180 CAVE_PREVIEW_PORT=8181 CAVE_MAILPIT_PORT=8125 \
  docker compose -p cave-other up --build -d --wait
```

## Edit your private homepage from an existing agent chat

On your personal homepage, select **授权并复制给 Agent** and paste the paragraph into the chat you already use. You can append your first edit request to the same message. The paragraph contains your Cave origin, a ten-minute one-time code and the address of the [HTTP protocol guide](internal/web/static/cave-agent.md). An agent with HTTP or terminal access to that origin can pair, read the current files and apply changes. For a localhost site, the agent needs access to your machine's local service.

Keep the homepage open. The preview refreshes when the agent registers a homepage message and again when changed files are saved. **再次复制说明** copies the same paragraph. Under **连接设置**, **重新授权并复制** issues a new code and replaces the prior connection. **断开连接** revokes access.

### Start a dedicated Codex CLI or Claude Code session

On your personal homepage, open **使用终端启动器**, download the Python launcher, and choose **为启动器生成配对码**. Use a macOS or Linux terminal with Python 3.9+ and your preferred CLI installed and signed in. Run the matching command from the download folder, using the Cave origin shown on your homepage:

```sh
python3 cave-agent.py --agent codex https://your-cave-site
python3 cave-agent.py --agent claude https://your-cave-site
```

Paste the pairing code at the hidden prompt and keep the homepage open. For Codex CLI, use a release with `/hooks` support (tested with 0.142.5), trust the temporary workspace, and review and enable its `UserPromptSubmit` and `Stop` hooks in `/hooks` before your first message. For Claude Code, review the workspace and its hooks if prompted. The original command without `--agent` still launches Claude Code. [OpenAI Docs on hook review](https://developers.openai.com/codex/hooks#review-and-trust-hooks)

Chat in the terminal window that opens. For example, ask “Change the homepage heading to My Studio.” Cave reloads the preview on each submitted message. Each turn gets a fresh directory with the current live HTML, CSS, JS and text files. Changed files are applied together at the end of the turn and the preview reloads again. An unchanged turn keeps the same revision. Other chats outside the paired session are independent.

A pairing code lasts ten minutes. The connection lasts up to one day and can be revoked from the homepage at any time. Issuing a new code replaces the prior connection. If the live page changes during a turn, the agent reads the new revision and reapplies the request once. An unapplied browser draft or a second conflict stops publication. The launcher reports where it kept the local files so you can resolve the draft and reapply the edit. Browser tabs reconnect and catch up from their last event.

## Verify

```sh
go test -race ./...
go vet ./...
python3 -B scripts/test_agent_hooks.py
CAVE_PREVIEW_BROWSER=chromium go test ./internal/preview -run TestBrowserScripts -count=1
./scripts/smoke.py
```

The smoke script requires Python 3 and a local Compose stack. It creates test accounts and publishes a test revision, so use it only with a disposable local database. It checks magic-link replay, project ownership and moderation, chat and personal-page isolation, streamed preview updates, exact-revision approval, and rejection of stale approvals. `TestFundingPostgreSQL` runs against an isolated schema in a disposable database when `CAVE_TEST_DATABASE_URL` is set.

## Boundaries and deployment

- Trusted handlers and the preview listener share a binary, not a web origin. Route separate hostnames to the two listeners. In production put both behind TLS, set `CAVE_APP_URL` and `CAVE_PREVIEW_URL` to their public origins, provide a random 32-byte hex `CAVE_PREVIEW_KEY`, and replace the test inbox with an SMTP relay (`CAVE_SMTP_ADDR`, `CAVE_MAIL_FROM`, `CAVE_SMTP_STARTTLS=true`, optional `CAVE_SMTP_USER` and `CAVE_SMTP_PASSWORD`). The app binds `CAVE_APP_ADDR` and `CAVE_PREVIEW_ADDR` and connects using `CAVE_DATABASE_URL`. Do not log login or preview grant URLs. See [preview constraints](internal/preview/README.md).
- Draft tools borrow the Nous tool contract, exact-match editing, and turn-loop design. They operate only on the authorized revision’s file map. User code is static HTML/CSS/JS, uses relative asset URLs, and is never executed by Go. Chat stores user-facing messages; tool traces are not retained between runs.
- Review uses a saved revision and rejects stale approvals. There is no automatic merge: an author can inspect and restart a stale draft from the latest published revision, then reapply edits. App review is independent of developer Git branches.
- SiliconFlow CN (Messages or Chat Completions) and optional OpenRouter are implemented behind the same runner. Compose intentionally stays on fake mode. See [paid-provider configuration](internal/funding/README.md) before enabling real traffic; fixture tests do not prove live model or billing compatibility.
