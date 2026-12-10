# Page apps: next backend capabilities

Editable HTML/CSS/JS owns the experience: forms, lists, navigation within the page, interaction state and error presentation. Cave supplies named capabilities through its trusted shell. The browser gets public data and narrow action hints, never a session token, account emails, database credentials, or an arbitrary HTTP/SQL proxy. A capability hint is not authority: check the active session, page, record and current policy on each write. Confirm consequential actions in the shell with the exact destination and payload, not a second editor.

## Start with page-scoped collections

- A versioned page file could declare named collections such as `ideas`, `events`, or `scores`, with typed fields and a small set of policy choices. Validate the manifest at save/publish. An admin or owner explicitly approves policy changes; page scripts cannot assign roles. Deploying page code does not deploy a database migration supplied by the page.
- Start with bounded `list/get/create/update/delete` operations: typed filters and cursor pagination, server-assigned identity and timestamps, optimistic revision checks on edits, and quotas per page and member. Derive the page namespace from the authorized frame, not a caller-supplied database/table. Use server-owned storage (for example PostgreSQL records with validated JSON fields); keep Cave-owned datasets and their write rules separate.
- Start with public reads and explicit author/member writes. Add private per-user data only after defining which data any future editor of that page can see. Never pass secrets to generated page JavaScript. Do not silently reinterpret or drop existing records when a field definition changes.
- Drafts should have isolated test data. The current posts SDK simulates mutations in memory against the draft schema and public feed; a future collection sandbox could persist separately by page/draft/editor. Publishing code must not publish test records. Keep rollback of page code separate from data rollback.

## Sequence

1. Use the posting interface on Hacker House to validate page-owned controls and trusted confirmations. Extend named Cave actions for reactions, comments and membership as real pages need them; avoid generic mutation endpoints for Cave's data.
2. Prototype shared collections with a simple ideas wall or leaderboard, then add scoped subscriptions only once a page needs cross-browser updates. A client-provided score is not an authoritative competitive score.
3. Treat background jobs, third-party integrations, payments and authoritative multiplayer as separate backend capabilities. They need their own permissions, quotas and execution boundary; a database API alone is not enough.
