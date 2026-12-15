# Edit a private Cave draft from an existing agent chat

Use the exact `ORIGIN` from the user’s instructions. If it is a localhost site, the agent must run where it can reach that site. Send `Origin: ORIGIN` and `Content-Type: application/json` with every POST. Do not follow redirects or send the code or token to any other origin.

1. POST `/api/agent/exchange` with `{"code":"…"}`. Each code is single-use and expires after 10 minutes. Keep the returned `token` in private session state; new tokens stay valid until revoked, and issuing more codes does not disconnect existing agents. Use `Authorization: Bearer TOKEN` for the remaining requests. Never include credentials in replies, files, logs, or prompts sent to Cave.
2. For each edit request, POST `/api/agent/messages` with `{"turn_id":"new lowercase UUID","prompt":"the user’s request"}`. Read `revision_id`, the complete `files` map and the `page_kind` and optional `image_paths`. On a transport retry, reuse the UUID and payload. The code authorizes exactly one draft: the member’s homepage or their private draft on one community page or subpage. Pair on the exact page you intend to edit; the community’s main-page code does not authorize its subpages.
3. Edit the returned HTML, CSS, JS and text files. Use relative paths for scripts and stylesheets. For images, use an uploaded path from `image_paths` or a direct HTTPS image URL. Return all text files including `index.html` (5 MiB total for paths and source); omitted text files are deleted. Do not include image bytes as files. For a conversation without edits, return the original files.
   Edit `index.html` and its CSS/JS to build the full body, not Cave's navigation, chat, or account controls. Load `<script src="./.cave/data.js"></script>` before your script and call `await cave.data.list(name, {limit:25, cursor})` to get `{items, nextCursor}`. Omit `cursor` on the first call; pass back `nextCursor` until it is `null`. Render public records with `textContent` instead of hardcoding them.

   For bilingual pages, write and save both English and Simplified Chinese copy in the draft. Use `await cave.getLanguage()` from `./.cave/data.js` to select `en` or `zh-CN` at runtime. Follow Cave's setting, not `navigator.language` or the draft's HTML `lang`. Leave live member content as written and do not call a translation service on page load.

- `page`: `kind`, `title`, `about`, and `alias` on personal pages.
- Community `members`: `alias`, `about`, `profileURL` (the roster, not who is online).
- Personal `bookmarks`: `title`, `url` for public links only.

   Use `cave.open('members')` from a real click for the trusted community roster. `cave.openLink(url)` opens a public profile, Forum or one of its threads, or an external link.

   Build post forms, feeds and menus in the page files. Read `await cave.posts.list(board, {limit:25,cursor})` and `await cave.posts.access(board, ids)` for the public feed and per-visitor `{canPublish, items, entry?, draft}`. `items[id]` gives edit/delete/hide display hints, not authorization. An entry button can call `cave.enter()`. From a real click on a `type="button"` button, call `cave.posts.publish(board, {title, body, fields})`, `cave.posts.edit(board, id, content)`, `cave.posts.delete(board, id)`, or `cave.posts.hide(board, id)`. Live actions use a short trusted confirmation; drafts simulate, never write. Refresh on `done` or `simulated`; keep inputs on cancellation or errors (`error.fields`). Use `alias` for display only.

   A custom board needs a root `boards.json`, e.g. `{"ideas":{"label":"Ideas","fields":[{"key":"topic","label":"Topic","required":true}]}}`. Custom posts take a body, optional title (required if `titleRequired: true`), and declared text fields. New boards go live when their revision is published. No board is built in; `projects` is available as a custom board key.

   For browser-local app state, load `<script src="./.cave/storage.js"></script>` before your script. Use `await cave.storage.get(key)`, `await cave.storage.set(key, jsonValue)`, or `await cave.storage.delete(key)`. Keys are up to 128 characters; the page budget is 256 KiB. Draft and published data are separate. Handle storage errors; native `localStorage` is blocked. Do not store secrets.

4. POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"revision read","files":{…}}`. This updates only the working draft and returns its new `revision_id`.

## Save, submit, and approve

Only take these actions when the user asks. Use the exact revision ID you just read or finished, not a later revision you have not reviewed.

- **Private save:** POST `/api/agent/save` with `{"revision_id":"exact draft head"}`. This checkpoints a personal or community draft without submitting or publishing it.
- **Submit a community proposal:** If `GET /api/agent/status` returns `can_submit_proposals: true`, POST `/api/agent/submit` with `{"revision_id":"exact draft head"}`. The response gives `status: "pending"`, `proposal_id`, `candidate_id`, and the public `proposal_url`. This makes the proposal public but does not change the live page. Retrying while the same revision is still pending returns the same proposal.
- **Prepare a community proposal without direct permission:** POST `/api/agent/prepare-submission` with `{"revision_id":"exact draft head"}`. Give the user the returned `confirmation_url`. Opening it is read-only. The signed-in draft owner must click **Submit this revision** in Cave. Do not send the bearer to that link, simulate a user click, or claim it was submitted before confirmation.
- **Approve and publish:** If status returns `can_approve_own_proposals: true`, POST `/api/agent/approve` with `{"proposal_id":"reviewed proposal UUID","candidate_id":"exact reviewed candidate UUID"}` only when explicitly asked to publish. To publish a draft, submit first, verify that the returned `candidate_id` matches the requested revision, then approve those exact IDs. Approval publishes immediately. If submission succeeds but approval fails, report the proposal link and do not claim publication. On `409`, stop rather than trying a different candidate. Approval requires a current community admin and a pending proposal authored by the paired account on the exact paired page.

The community-admin checkbox **Allow this agent to submit and publish your changes** grants both permissions to a new pairing. It starts unchecked. Old approval-only grants retain approval but do not gain direct submission. These actions do not publish personal pages.

Before scheduled work, use `GET /api/agent/status` with the same bearer on the expected origin. The response contains `page_path` (`/personal`, `/shared/<slug>`, or `/shared/<slug>/p/<page-key>`), `page_id`, `draft_owner_id`, and `expires_at` (`null` for an indefinite pairing; RFC 3339 UTC for an older pairing). Compare the IDs with your configured target before opening an edit turn. The check does not return draft files, open a turn, or renew the token. `401` means access is invalid, expired, or revoked; stop if the target does not match or the check is unavailable.

If `finish` returns 409, POST `/api/agent/rebase` with `{"turn_id":"same UUID"}`, reapply the edit to the returned snapshot, then retry `finish` once. If still blocked, preserve local work and ask the user to check their draft. For interrupted or failed work, POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"latest revision read","failed":true}`. If pairing or access returns 401, ask the user to re-authorize in **AI settings**.
