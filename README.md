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

The landing page links to **Forum** (`/forum`), **Users** (`/users`), and **Communities** (`/directory`). Communities lists each community as `name | About`; the full description appears on its page and page admins can edit it from **Admin**. Find Hacker House and its project board through Communities. Members can start a blank community from **Create community** (`/directory/new`, linked in the header on My Home); the creator becomes its page admin. To delete a community, an admin proposes it from **Admin**; every admin must agree (they vote from their notifications). Then every member is notified and has a week to step up as an admin: everyone who steps up becomes an admin and the community stays, and the earlier admins choose whether to stay on. If no one steps up, the community is soft-deleted (page kind `deleted`, data kept). Members see their notifications at **Notifications** (`/notifications`) in the header, with the unread count beside the link. Local-agent tools are in **My Home → AI settings**. **Communities** and **About Cave** (`/about`) sit together in the header, with Chinese above English in their page titles.

Every community has a public **Members** roster in its toolbar, even in published view. Joining is open by default. Community admins can turn off **Allow anyone to join** in **Admin** to require an invitation, or use **Add user** to invite an approved member by alias. Only the recipient can accept or decline in **Notifications**; pending invites stay in the badge until answered. The page and roster stay public, and membership does not change posting or editing permissions. Current admins are listed automatically. Link to `/shared/{slug}/join` to open the membership section of the roster. On a community canvas, a custom button can call `parent.postMessage({type: 'cave:join-community'}, '*')` on click. Neither path joins on its own or bypasses invite-only mode.

Community admins can promote people who have joined from **Members → Make admin** and remove another admin from **Admin → Remove admin**. Removal leaves the person on the roster. The creator is protected from removal by others, and these controls are paused while deletion is in progress. A creator can still voluntarily step down through a handover. The original seeded Hacker House admin is recorded as its creator.

Each member can create up to five communities per week, starting with creations after this limit is enabled. The quota resets Monday at 00:00 UTC. Failed attempts do not count; deleting a community does not restore a slot.

New users choose **Create an account**, enter their email, and follow the verification link (in Mailpit locally). On **Enter**, they set a password and submit an alias and short public intro. By default, this creates their workspace and public profile immediately. With `CAVE_REQUIRE_APPROVAL=yes`, new submissions go to **My Home → Entry queue** and count toward root admins’ **Notifications** badge until reviewed. Approval emails a link to My Home; if SMTP fails, retry from the queue. Returning users sign in with email and password. Members who had an account before passwords were introduced use **Forgot password?** once; no new application is needed.

The public **Users** directory (`/users`), linked from the landing page, lists each approved member’s alias and **About me** on one line. The alias links to the public profile and published homepage (`/members/{id}`), also linked from forum bylines. Members can edit their alias and intro in **My Home → Settings**. The editable workspace and chats stay private. On **Enter**, the checkbox to share your sign-in email starts checked. Uncheck it to keep your address out of the directory, or change the choice later in **My Home → Settings**. Existing accounts start unshared. Approved, signed-in members can click **Show email** for an active member who shares their address. Addresses aren’t included in the directory before the click or shown on public profiles. Intros submitted under the earlier private wording aren’t published.

**My Home** opens on the published homepage or, if none is published, your public profile. Choose **Edit draft** to edit and **View published page** to switch back without losing edits. **Save privately** updates your private saved version. **Publish this version** (or **Publish update**) shares the exact revision you’re previewing at your public profile link. Subsequent saves and edits stay private until you publish again. **Unpublish** removes the public canvas and its Cave-hosted assets without deleting edits or hiding your public profile and links. Existing private saves are not published automatically.

**Download source** in My Home and the community and Forum toolbars downloads a ZIP of the draft or published page you’re viewing. It includes the page files and uploaded images, not Cave’s UI, live data, or browser storage. Static pages can be hosted elsewhere; replace any Cave-specific APIs to keep those features working. Downloads are for signed-in members, and private drafts are available only to the member editing them.

`admin@cave.test` is the local default for both root and shared-page admin. On a fresh install, use **Forgot password?** to verify the configured root email and set its initial password. Root admins come from `CAVE_ROOT_ADMIN_EMAILS` and review membership; `CAVE_ADMIN_EMAIL` seeds separate shared-page grants. Use **Communities → Hacker House** to reach the shared board. **My Home → Links** saves websites and app links with optional titles. Bare domains get `https://`; app links such as `mailto:`, `tel:`, and `magnet:` require a compatible browser or app. Cave never fetches bookmarks, and executable and browser-internal schemes are blocked. Bookmarks are private unless you choose to show them on your public profile; you can edit, unshare, or remove them at any time. After connecting an AI credential, try `Add an introduction` in your homepage chat, or start a chat in the Hacker House editor to edit a shared draft. To try the workflow without a key, explicitly start Compose with `CAVE_AI_PROVIDER=fake`. Demo mode returns canned replies and adds the prompt to the draft HTML; it is not a real model.

On the **AI settings** tab, connect an **OpenAI API key**, an **Anthropic API key** from the Claude Console, a **DeepSeek API key** from the DeepSeek Platform, or a Codex sign-in (paste just `tokens.access_token` from your local `~/.codex/auth.json` into **Codex OAuth access token**, not the whole file or a refresh token). Once one is connected, **AI settings** shows a model switch for it (e.g. `deepseek-flash` or `deepseek-v4-pro` for DeepSeek); Cave remembers each member's choice per credential type. Any of them lets chat edit private and shared drafts; shared edits still need admin approval. Only one credential is active per Cave sign-in, and Cave does not silently fall back if the provider rejects it. Cave doesn't accept Claude subscription sign-in tokens, since Anthropic's terms keep those to its own apps; to use a Claude plan, pair Claude Code instead (below).

Cave can also lend members a **shared AI account** that the operator pays for. Set `CAVE_SHARED_AI_KEY` on the server; it speaks the Anthropic Messages format by base URL like a nous provider, defaulting to DeepSeek (`CAVE_SHARED_AI_BASE_URL=https://api.deepseek.com/anthropic`, `CAVE_SHARED_AI_MODELS=deepseek-v4-pro,deepseek-flash`, thinking off unless `CAVE_SHARED_AI_THINKING=enabled`). Root admins open **Root admin** from My Home (`/admin`) to switch the shared account's model, allow or revoke members, set weekly token caps (a site default plus optional per-member caps; input plus output tokens, reset Monday 00:00 UTC), and see every member's token totals. Caps are checked before each shared model call, so a run can finish one call past the cap; members see this week's usage in AI settings. An allowed member chats on the shared account whenever they have no credential of their own; their own key or token always takes precedence. Revoking access stops the member's next model call.

**Root admin → Members online** updates automatically while the tab is visible. It counts each approved member once if they had a signed-in Cave tab visible in the past two minutes. It does not show who's online.

In **Root admin**, **Automatically allow shared AI for new members** starts checked. It grants access at admission (not at email verification for applicants) under the normal weekly cap. Unchecking it does not revoke existing grants, and signing in again never restores a manually revoked grant. **Suspend** signs a member out, revokes outstanding account email links and paired agents, and blocks shared AI while suspended. **Unsuspend** lets them sign in again without restoring old sessions or pairings. Account data, public posts, memberships, and community roles are retained. Configured root admins cannot be suspended from this page.

The chat dock has **AI Chat** and **Messages** tabs. In AI Chat, start a new chat or open a dated chat from **Chat history** without reloading the page. Click **×** and confirm to remove that chat and its messages. This does not undo draft edits or reset token usage. Approved members can search by public alias in Messages or start a conversation from another member’s profile. Messages are plain text, visible only to the two participants in Cave, and never sent to an AI provider. The dock shows your total as **Messages (3)** and refreshes it while the browser tab is visible. Reading messages clears them from the count. Sending is limited to 20 messages per rolling minute per member.

The built-in chat keeps `guidance.md` in a stable, cacheable system prefix, not in conversation history. Stateless requests still include the prefix; cache hits are decided by the provider. Direct Anthropic calls request a one-hour prompt cache; DeepSeek and other compatible endpoints keep their own defaults. Both request defaults are set in `internal/ai/anthropic.go`. **Token usage** starts with an estimate of the entire conversation’s user and assistant messages (four UTF‑8 bytes per token), not model context or spend. **Cached** is from the newest model call; **cumnew** adds up input not served from cache across all calls for the latest send, including cache writes. Older chats show a dash for `cumnew` until the next metered send. Provider accounting and shared limits are unchanged. Around 200,000 input tokens, Cave runs a full compaction before the next message: the selected model summarizes the whole live conversation, with no verbatim tail. The visible transcript and draft remain unchanged. Send `/fullcompact` or `/fullcompact focus on the remaining work` to compact early. Summary calls count toward normal AI usage, and a failed compaction leaves the previous context intact. If you change AI providers, start a new chat to avoid sending prior context to the new provider. Every call is logged per member, chat, and credential in `ai_usage`.

Every AI-editable page (personal, community, and the Forum landing) uses one sandboxed HTML/CSS/JS document as its body. Built-in chat and paired agents edit the same files; the draft, pinned proposal, and published views use the same renderer. New communities start with a blank canvas section and editable starter markup for live name, About, and projects. A custom layout can move or replace that markup, such as a grid with live projects and members in separate columns. Community pages and the Forum open on the live revision. **Edit draft** opens your editing view on the same page, and **View published page** returns to the live revision. Pages can build their own forms and feeds with the [posting API](internal/preview/README.md#posting-boards), including custom boards declared in `boards.json`. Hacker House and starter communities render their project forms, cards, author controls and moderation actions in editable page files. Cave handles permissions and a short read-only confirmation for live writes. Draft interactions simulate changes without writing to the live board. Joining and the AI chat stay in trusted Cave UI. See [future page-app capabilities](deploy/page-apps-design.md) for a page-scoped collections design. The [live page data SDK](internal/preview/README.md#live-page-data) can also link to trusted screens.

Community edits stay private until submitted as a proposal. Submitting again updates your pending proposal for that page, even after rebasing. Its link, likes, and comments stay the same. A new submission after approval or rejection opens a new proposal. Anyone can view a submitted revision fullscreen, read its diff, and see its discussion. Approved members can like or unlike once per proposal and leave public comments. Community admins can hide comments and are the only ones who can approve or reject a proposal. A decision applies only to the revision shown to that admin; if the proposal changed, they must review it again. Likes do not affect publication, and discussion remains after a decision. Project posts and membership update independently of revisions. Signed-in members can edit their own draft and use the same AI credential as My Home. A supported OpenAI or Anthropic API key can attach a screenshot for a visual check; Cave does not capture the browser automatically or keep screenshots in the transcript.

Anyone can read **Forum**. Signed-in members can publish plain-text posts, comment, and like or unlike a post. Authors can permanently delete their own posts along with the thread’s comments and likes. **My Home → Settings** lets members set their public alias, which also updates the byline on older posts and comments. Cave never uses the sign-in address as a byline. The seeded admin can hide posts and comments. Edits to the Forum landing still go through the page proposal workflow.

Only paste a key or token into a Cave instance you trust. Credentials are session-only by default and are never saved in chat history. If enabled, **Remember on my account** saves one encrypted personal credential per account in PostgreSQL (OpenAI, Anthropic, DeepSeek, or Codex) across sign-out and restarts. Opting in again replaces the saved credential. An unchecked replacement forgets the saved credential of the same type; a different unchecked credential overrides it only for this sign-in. **Remove key** or **Remove token** deletes Cave’s saved copy, not the credential at the provider. Remembering a Codex access token does not change its expiry; Cave does not accept or store refresh tokens. Do not capture credential form bodies in proxies or observability tools.

The chat activity line shows tools as they run. Chat can search the draft and statically check links and assets without executing page code. **Undo last AI edit** restores the draft from before the last editing run, including multi-step edits. It does not unpublish or withdraw submitted proposals. Uploads and paired-agent edits clear the undo point.

Ask chat to add a button for any public HTTPS app URL; there’s no per-page app count or domain allowlist. Cave shows the external host and asks before loading it. The panel allows scripts, forms, sandboxed popups, and fullscreen, but not top-level navigation, same-origin privileges, or device access. Apps that refuse framing or require a full login can be opened in a new tab. Links are part of the draft: Undo works, and shared pages still require proposal approval.

Optionally set `CAVE_BRAVE_SEARCH_KEY` in the Compose environment (or the server’s `/etc/cave/app.env`) to enable **Search the web**. Only the separate public keyword field is sent to Brave, not the rest of the message or draft. Cave limits this to one search per message, 10 per member and 100 site-wide per UTC day. Leave the key unset to disable the tool.

To run a second branch alongside this one, give it distinct ports and a separate Compose project name:

```sh
CAVE_APP_PORT=8180 CAVE_PREVIEW_PORT=8181 CAVE_MAILPIT_PORT=8125 \
  docker compose -p cave-other up --build -d --wait
```

## Edit a draft from an existing agent chat

Open **AI settings** on **My Home** or on a community page. Choose **Authorize and copy** and paste the instructions into a trusted agent chat that can make HTTP requests. The instructions include a ten-minute one-time code and the [HTTP protocol guide](internal/web/static/cave-agent.md). For a localhost site, the agent must run somewhere it can reach the local service.

Browser chat and the paired agent edit the same private draft, with a 5 MiB limit for source files and their paths. The browser chat reads source in chunks; its model context does not grow to 5 MiB. The page shows the updated draft preview. Use the publishing controls on **My Home**, or **Submit for review** on a community page. Only a community admin can approve and publish the exact proposal. Pairing cannot edit other members’ drafts or publish their content.

### Start a dedicated Codex CLI or Claude Code session

In **AI settings**, open **Use the terminal launcher**, download the Python launcher, and choose **Generate launcher code**. From the download folder, run the matching command using the Cave origin shown in settings:

```sh
python3 cave-agent.py --agent codex https://your-cave-site
python3 cave-agent.py --agent claude https://your-cave-site
```

Paste the pairing code at the hidden prompt and keep the homepage open. For Codex CLI, use a release with `/hooks` support (tested with 0.142.5), trust the temporary workspace, and review and enable its `UserPromptSubmit` and `Stop` hooks in `/hooks` before your first message. For Claude Code, review the workspace and its hooks if prompted. The original command without `--agent` still launches Claude Code. [OpenAI Docs on hook review](https://developers.openai.com/codex/hooks#review-and-trust-hooks)

Each turn gets a fresh directory with the current draft’s HTML, CSS, JS, and text files. Edits update the draft preview; an unchanged turn keeps the same revision. If the draft changes during a turn, the agent can reapply its edit once against the new head. On another conflict, the launcher keeps the attempted edits locally.

Pairing survives browser sign-out for up to 24 hours. **Disconnect** in AI settings revokes access; issuing a new code replaces the prior connection for that draft only. Cave stores an idempotency digest, not the paired agent’s prompt text. Download the current launcher to work with drafts larger than 1 MiB.

## Page images

Ask chat to find an image and place it on the page; it searches Wikimedia Commons for public-domain or CC0 photos. You can also give it a direct HTTPS image URL. The browser loads linked images from their original host; Cave does not store a copy. For a revision-pinned copy, use **Upload images** in either editor (PNG, JPEG, or GIF up to 2 MiB). Neither method makes the change public until the member publishes their personal page or a community admin approves the shared revision. Data URLs remain blocked.

## Verify

```sh
go test -race ./...
go vet ./...
python3 -B scripts/test_agent_hooks.py
CAVE_PREVIEW_BROWSER=chromium go test ./internal/preview -run TestBrowserScripts -count=1
./scripts/smoke.py
```

The smoke script requires Python 3 and a local Compose stack started with `CAVE_AI_PROVIDER=fake`. Pass `--require-approval` if the fixture runs with `CAVE_REQUIRE_APPROVAL=yes`. It creates test accounts and publishes a test revision, so use it only with a disposable local database. It checks verification and reset link replay, password sign-in, project ownership and moderation, chat and personal-page isolation, streamed preview updates, exact-revision approval, and rejection of stale approvals. The PostgreSQL integration tests run against isolated schemas in a disposable database when `CAVE_TEST_DATABASE_URL` is set.

## Future pair editing

Share the draft, not the chat or the published page. A draft points to an immutable revision and moves only when an edit matches its expected head. Keep the private `(page_id, user_id)` drafts for now; if pairing is added, give each shared draft its own ID and invite-only membership. Both collaborators would follow that draft’s head in the trusted editor, which checks access before issuing an exact-revision preview link. Publishing still goes through the existing proposal flow.

This is a design constraint, not a new feature. No collaboration tables, real-time merge engine, or preview sandbox changes are needed now.

## Boundaries and deployment

For the single-server deployment, see [the VPS runbook](deploy/README.md).

- Trusted handlers and the preview listener share a binary, not a web origin. Route separate hostnames to the two listeners. In production put both behind TLS, set `CAVE_APP_URL` and `CAVE_PREVIEW_URL` to their public origins, provide a random 32-byte hex `CAVE_PREVIEW_KEY`, and replace the test inbox with an SMTP relay (`CAVE_SMTP_ADDR`, `CAVE_MAIL_FROM`, `CAVE_SMTP_STARTTLS=true`, optional `CAVE_SMTP_USER` and `CAVE_SMTP_PASSWORD`). The app binds `CAVE_APP_ADDR` and `CAVE_PREVIEW_ADDR` and connects using `CAVE_DATABASE_URL`. Do not log login or preview grant URLs. See [preview constraints](internal/preview/README.md).
- Draft tools borrow the Nous tool contract, exact-match editing, and turn-loop design. They operate only on the authorized revision’s file map. User code is static HTML/CSS/JS, uses relative asset URLs, and is never executed by Go. Chat stores user-facing messages; tool traces are not retained between runs.
- Review uses a saved revision and rejects stale approvals. Untouched community drafts follow the latest published revision automatically. To keep private work, use **Rebase onto latest**: Cave merges independent edits. For conflicts, compare the sandboxed draft and published page side by side, choose a version, or open a rebase chat that already has the selected file’s original, draft, and published versions. Review the combined preview before saving privately. Rebase chat history stays in the comparison tab; its suggestions never save or publish on their own. A rebase does not change an existing proposal; submit a new one for the rebased revision. App review is independent of developer Git branches.
- Providers follow nous: OpenAI Responses (API key or Codex token) and Anthropic Messages (API key), behind one `ai.Provider` interface. Compose has no default model; users bring their own credential unless demo mode (`CAVE_AI_PROVIDER=fake`) is enabled. The earlier Chat Completions providers (SiliconFlow, OpenRouter) and the paid budget ledger were removed; restore them from commit `4c89803` (`internal/ai/chat.go`, `internal/funding`) if needed. Fixture tests do not prove live model compatibility.
