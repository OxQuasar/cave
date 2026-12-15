# Edit a private Cave draft from an existing agent chat

Use the exact `ORIGIN` from the user’s instructions. If it is a localhost site, the agent must run where it can reach that site. Send `Origin: ORIGIN` and `Content-Type: application/json` with every POST. Do not follow redirects or send the code or token to any other origin.

1. POST `/api/agent/exchange` with `{"code":"…"}`. Each code is single-use and expires after 10 minutes. Treat the code and returned `token` as opaque strings. Keep the token in private session state; new tokens stay valid until revoked, and issuing more codes does not disconnect existing agents. Use `Authorization: Bearer TOKEN` for the remaining requests. Never include credentials in replies, files, logs, or prompts sent to Cave.
2. Verify the grant and exact target with the read-only status check below. For each edit request, POST `/api/agent/messages` with `{"turn_id":"new lowercase UUID","prompt":"the user’s request"}` (add `page_id` for a community pairing). Read `revision_id`, the complete `files` map and the `page_kind` and optional `image_paths`. On a transport retry, reuse the UUID and payload, including the exact page.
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
- **Submit a community proposal:** If `GET /api/agent/status` returns `can_submit_proposals: true`, POST `/api/agent/submit` with `{"revision_id":"exact draft head"}`. The response gives `status: "pending"`, `proposal_id`, `candidate_id`, and `proposal_url`. This does not change the live page. Only the owner and current community admins can view a proposal on an unpublished subpage. Retrying while the same revision is still pending returns the same proposal.
- **Prepare a community proposal without direct permission:** POST `/api/agent/prepare-submission` with `{"revision_id":"exact draft head"}`. Give the user the returned `confirmation_url`. Opening it is read-only. The signed-in draft owner must click **Submit this revision** in Cave. Do not send the bearer to that link, simulate a user click, or claim it was submitted before confirmation.
- **Approve and publish:** If status returns `can_approve_own_proposals: true`, POST `/api/agent/approve` with `{"proposal_id":"reviewed proposal UUID","candidate_id":"exact reviewed candidate UUID"}` only when explicitly asked to publish. To publish a draft, submit first, verify that the returned `candidate_id` matches the requested revision, then approve those exact IDs. Approval publishes immediately. If submission succeeds but approval fails, report the proposal link and do not claim publication. On `409`, stop rather than trying a different candidate. Approval requires a current community admin and a pending proposal authored by the paired account on the exact target page.

A community admin can opt a new community or exact-page pairing into both permissions with the **Allow this agent to submit and publish your changes** checkbox for that scope. It starts unchecked. A community opt-in covers the paired admin’s own changes across the community, including first publication of an unpublished subpage they own. Existing pairings retain their original permissions. These actions do not publish personal pages.

## Pairing scope and target preflight

- **Pair community and copy** authorizes one owner’s private drafts across one community. Pin the trusted origin, `community_id`, and `draft_owner_id` from Cave’s instructions. Before editing an exact page, call `GET /api/agent/status?page_id=PAGE_UUID`. Check `scope: "community"`, the pinned IDs, the requested `page_id`, and its expected `parent_page_id` (`null` for the root). Get the page ID from Cave’s trusted editor link, settings, or a verified creation receipt; there is no list API. Use URLs for navigation, not identity.
- Include the exact `page_id` in the JSON for **messages, finish (including `failed`), rebase, save, prepare-submission, submit, and approve**. Keep that target for the entire turn and its retries. There is no default page.
- **Pair only this page → Authorize and copy**, **Authorize and copy** on My Home, and the terminal launcher pair only with the current page. Use `GET /api/agent/status` without a target, and compare `page_id` and `draft_owner_id` with the expected draft. Existing grants keep their scope and permissions.

Status is read-only: it returns `page_path` and `expires_at` (`null` for a non-expiring grant; RFC 3339 UTC for an older grant), but does not return files, open a turn, or renew the token. Before scheduled work, stop if the check is unavailable or any ID does not match. `401` means access is invalid, expired, or revoked; ask the user to re-authorize. A community target missing from the request is a `400`; an inaccessible or wrong-community target is a `403`.

If `finish` returns 409, POST `/api/agent/rebase` with the same `turn_id` and, for a community pairing, the same `page_id`. Reapply the edit to the returned snapshot and retry `finish` once. If still blocked, preserve local work and ask the user to check their draft. For interrupted or failed work, call `finish` with the original `turn_id`, the latest `revision_id` read, `failed: true`, and the same `page_id` for a community pairing.

## Create an unpublished subpage

Only when asked, and when community status for the intended parent reports `can_create_subpages: true`, POST `/api/agent/subpages` with `{"request_id":"new lowercase UUID","parent_page_id":"exact parent UUID","name":"Title"}`. The parent must be published and the grant owner must still be a community admin. On a transport failure, retry with the same request ID, parent, and name. The response gives `request_id`, `community_id`, `draft_owner_id`, `parent_page_id`, `page_id`, `page_path`, and `editor_url`. Verify the receipt and preflight the new exact page before editing it with the same bearer. On `409`, report the conflict rather than creating a different page. Unpublished titles are case-insensitively unique only among the owner's unpublished siblings; they do not reserve a public title. Treat `page_path` as opaque: it stays the same after approval, even if a public sibling has the same title.

The owner can find the child under **Unpublished subpages** in the parent editor. It stays private after submission: only the owner and current community admins can see the submitted candidate. First approval publishes that exact revision and reveals the child without changing the parent. With the community opt-in, the agent may submit and approve the paired admin’s own unpublished child; otherwise use signed-in submission and review.
