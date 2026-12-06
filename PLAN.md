# Hacker House MVP plan

## Goal

Help Hacker House attendees find projects that need their skills, post or update their own projects, and use AI chat to edit real webpage code without changing the live page until the edit is approved.

## Scope and permissions

| Surface | MVP behavior |
| --- | --- |
| Home | Public landing page linking to Hacker House. Start with no announcements. Home is a site landing page, not a third page type. |
| Hacker House | A pre-created, publicly readable shared page with a seeded admin group. Signed-in participants can post a project with a title, short description, what help they still need, and a contact link. Make it clear that the post and contact link are public. |
| Personal page | Create one automatically on first email sign-in. Only the owner can view, edit, and apply changes to it. It stays private in the MVP. |
| AI chat | Each signed-in user has private chat threads. Chat can edit arbitrary HTML, CSS, and browser JavaScript in an authorized page draft, not just choose preset components. Alpine is optional in generated pages. Chat cannot approve proposals or change live pages directly. |

- **Project posts publish immediately.** Authors can edit their posts without approval; page admins can hide them. The project board remains a trusted app surface, independent of AI-editable page files.
- **Shared-page code needs approval.** A signed-in participant can submit a draft revision. A page admin reviews its diff and preview, then approves or rejects it. An approval publishes that exact revision only if its base revision is still live; otherwise the author must reconcile and resubmit. Rejection leaves the live page unchanged.
- There are two user page types: **personal** and **shared**. Events and communities use the same shared type. Defer self-serve community creation and admin-group management.

## Architecture and live preview

- **Trusted app:** Go serves HTML templates, Alpine.js, and the HTTP API. PostgreSQL stores users, sessions, roles, projects, chat history, proposals, and revision snapshots. Keep the chat stream and preview controls in JavaScript modules so the editor can evolve without changing the Go API. No Svelte, Node, or per-page build step is required for the MVP.
- **Drafts:** Keep a separate draft per user and page. Go validates access and edit paths, then saves each completed batch of file edits as an immutable revision. Check the expected draft revision before saving so overlapping edits cannot silently overwrite one another. Start with snapshots and diffs, not shared Git worktrees. App-level page approvals are separate from merging developer branches into `master`.
- **Preview:** Go streams chat output and a `preview_updated` event after saving a revision. Alpine changes the iframe URL to that revision; only the iframe reloads, and chat keeps streaming. This is live reload, not hot module replacement. Review uses a pinned revision, so later draft edits cannot change the preview an admin is approving.
- **Code boundary:** Serve generated files from a dedicated site separate from the signed-in app, with no app session cookies or privileged API access. Embed previews in a sandboxed iframe and enforce access to private pages and drafts using short-lived, revision-scoped preview grants issued after Go checks permissions. The same static files are previewed and published. Defer user-authored server code, custom build tooling, and npm dependency installs; a sandboxed build step can be added later without replacing the revision workflow.
- **Funded AI:** Use one DeepSeek model through OpenRouter. Keep provider credentials in Go and reserve against both the user allowance and total event budget before each provider request. Persist usage and start with one active run per thread. Pin the model and configure budget limits before enabling real credits.

## Local development and build order

1. Set up a Compose dev environment (rootless Podman on this host) with Go, PostgreSQL, a local inbox for magic links, and a separate preview site. Seed Hacker House and its admins. Use a deterministic fake AI provider by default; both development branches should be able to demo without provider credentials or spending credits.
2. Ship email sign-in, automatic personal pages, and the public project board. Verify that a participant can browse, sign in, post, and see the post live immediately.
3. Build the editing loop with fake AI first: edit real files, stream a revision update, display the live draft, review the diff, and publish the pinned revision after owner confirmation or shared-page admin approval.
4. Wire in OpenRouter and enforce per-user and event budgets. Use the same demo and acceptance checks to compare the parallel branches before merging.

## Acceptance checks

- A visitor can reach Hacker House and browse projects without signing in. A first-time sign-in creates exactly one private personal page.
- A participant can publish and update their own project immediately. Another participant cannot edit it, and an admin can hide it from the public listing.
- Fake AI changes a real HTML, CSS, or JS file. The iframe reloads to the saved revision without reloading the editor or interrupting the chat stream.
- A second user cannot read another user's chat, personal page, or private draft. Generated pages do not receive app session cookies.
- A submitted shared-page revision does not change the live page before approval. Non-admins cannot approve. Later draft edits do not change what the admin reviews or publishes, and stale proposals cannot overwrite a newer live revision.
- Concurrent chat requests cannot spend the same remaining allowance or event budget. The full local demo works without an OpenRouter key.
