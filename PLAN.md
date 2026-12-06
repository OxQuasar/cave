# Hacker House MVP plan

## Goal

Help Hacker House attendees find projects that need their skills, post or update their own projects, and use AI chat to edit real webpage code without changing the live page until the edit is approved.

## Scope and permissions

| Surface | MVP behavior |
| --- | --- |
| Landing page | Public entry with email sign-in. After sign-in, go to the user's private homepage. The landing page is not a third page type. |
| Shared page | One page type for events and communities, routed by slug. Hacker House is the first seeded instance. It is public to read; signed-in participants post projects with a title, short description, help needed, and a public contact link. |
| Personal page | Each user's private homepage, created automatically on first sign-in. It lists shared pages under Links and opens AI chat in a fixed, collapsible bottom-right panel, already scoped to the user's personal draft. Only the owner can view, edit, and apply changes. |
| AI chat | Each signed-in user has private chat threads. Chat can edit arbitrary HTML, CSS, and browser JavaScript in an authorized page draft, not just choose preset components. Alpine is optional in generated pages. Chat cannot approve proposals or change live pages directly. |

- **Project posts publish immediately.** Authors can edit their posts without approval; page admins can hide them. The project board remains a trusted app surface, independent of AI-editable page files.
- **Shared-page code needs approval.** A signed-in participant can submit a draft revision. A page admin reviews its diff and preview, then approves or rejects it. An approval publishes that exact revision only if its base revision is still live; otherwise the author must reconcile and resubmit. Rejection leaves the live page unchanged.
- There are two user page types: **personal** and **shared**. Events and communities use the same shared type. Defer self-serve community creation and admin-group management.

## Architecture and live preview

- **Trusted app:** Go serves HTML templates, Alpine.js, and the HTTP API. PostgreSQL stores users, sessions, roles, projects, chat history, proposals, and revision snapshots. Keep the chat stream and preview controls in JavaScript modules so the editor can evolve without changing the Go API. No Svelte, Node, or per-page build step is required for the MVP.
- **Drafts:** Keep a separate draft per user and page. Go validates access and edit paths, then saves each completed batch of file edits as an immutable revision. Check the expected draft revision before saving so overlapping edits cannot silently overwrite one another. Start with snapshots and diffs, not shared Git worktrees. App-level page approvals are separate from merging developer branches into `master`.
- **Preview:** Go streams chat output and a `preview_updated` event after saving a revision. Alpine changes the iframe URL to that revision; only the iframe reloads, and chat keeps streaming. This is live reload, not hot module replacement. Review uses a pinned revision, so later draft edits cannot change the preview an admin is approving.
- **Code boundary:** Serve generated files from a dedicated site separate from the signed-in app, with no app session cookies or privileged API access. Embed previews in a sandboxed iframe and enforce access to private pages and drafts using short-lived, revision-scoped preview grants issued after Go checks permissions. The same static files are previewed and published. Defer user-authored server code, custom build tooling, and npm dependency installs; a sandboxed build step can be added later without replacing the revision workflow.

## AI orchestration, providers, and budgets

- **Reuse Nous:** Start with its tool schema/result types, exact-match edit semantics, and streamed turn/tool loop. Extract or adapt the small provider-neutral core behind a Go interface that accepts an explicit tool registry, chat history, and event sink. Use the same runner with a fake or paid provider. Do not run the full Nous daemon or depend on a developer's `~/nous` checkout at runtime.
- **Cave owns permissions and state:** Bind the runner to one authorized draft. Adapt Nous-style list/read/write/edit tools to Cave's revision store rather than passing model-supplied paths to the host filesystem. Do not register shell, fetch, subagent, or publish tools. Cave owns chat persistence in PostgreSQL, the one-active-run-per-thread rule, revision commits, and approval checks.
- **Provider selection:** Support SiliconFlow CN directly. First test whether Nous's Anthropic Messages codec can be reused with SiliconFlow's documented `https://api.siliconflow.cn/v1/messages`: use explicit SiliconFlow bearer auth, omit Anthropic-specific cache options, and verify a streamed tool call and its follow-up. If that path does not fit, use SiliconFlow's OpenAI-compatible `https://api.siliconflow.cn/v1/chat/completions`, also the protocol for the optional OpenRouter profile. Nous's existing OpenAI adapter uses Responses, not Chat Completions; a base URL override alone does not make it compatible. Select one paid provider and a tool-capable model per event; keep `fake` as the local default and all credentials server-side. No automatic fallback between providers.
- **Streaming:** Normalize text, tool-call deltas, and usage without changing the browser API. Execute tools only after the provider turn completes with valid tool inputs; return results with their call IDs. Keep reasoning deltas separate from user-visible text. Emit `preview_updated` only after Cave commits the edit batch.
- **Billing:** Reserve against the user allowance and event budget before every provider request, including follow-ups and retries. Normalize SiliconFlow's reported tokens against configured CNY rates; do not assume OpenRouter's `usage.cost` field exists. For OpenRouter, reconcile against reported USD cost. Keep the event ledger in the selected provider's currency. SiliconFlow's `max_tokens` excludes reasoning, so keep paid traffic disabled until we can bound billable output for the chosen model. If usage is missing, hold the reservation pending reconciliation rather than treating the call as free.

## Local development and build order

1. Set up a Compose dev environment (rootless Podman on this host) with Go, PostgreSQL, a local inbox for magic links, and a separate preview site. Seed Hacker House and its admins. Use a deterministic fake AI provider by default; both development branches should be able to demo without provider credentials or spending credits.
2. Ship email sign-in, automatic personal pages, and the public project board. Verify that a participant can browse, sign in, post, and see the post live immediately.
3. Integrate the narrow Nous runner and draft tools against the fake provider first: edit real files, stream a revision update, display the live draft, review the diff, and publish the pinned revision after owner confirmation or shared-page admin approval.
4. Wire in SiliconFlow CN first, then the optional OpenRouter profile. Test both stream formats with fixtures; smoke-test a streamed edit with the configured paid model before enabling event traffic. Use the same demo and acceptance checks to compare the parallel branches before merging.

## Acceptance checks

- The public landing page leads to sign-in. A first-time sign-in creates exactly one private homepage and opens its chat without a separate setup step. The panel collapses and reopens without losing the conversation.
- The private homepage links to Hacker House under Links. Shared pages use `/shared/{slug}` and remain public to read directly.
- A participant can publish and update their own project immediately. Another participant cannot edit it, and an admin can hide it from the public listing.
- Fake AI changes a real HTML, CSS, or JS file. The iframe reloads to the saved revision without reloading the editor or interrupting the chat stream.
- A second user cannot read another user's chat, personal page, or private draft. Generated pages do not receive app session cookies.
- A submitted shared-page revision does not change the live page before approval. Non-admins cannot approve. Later draft edits do not change what the admin reviews or publishes, and stale proposals cannot overwrite a newer live revision.
- The fake provider exercises the same runner and draft tools as the paid providers. An incomplete tool-call stream, an invalid file path, or an unknown tool cannot modify a draft.
- Concurrent chat requests cannot spend the same remaining allowance or event budget. The full local demo works without any paid provider key.
