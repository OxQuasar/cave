# Edit a private Cave draft from an existing agent chat

Use the exact `ORIGIN` from the user’s instructions. If it is a localhost site, the agent must run where it can reach that site. Send `Origin: ORIGIN` and `Content-Type: application/json` with every POST. Do not follow redirects or send the code or token to any other origin.

1. POST `/api/agent/exchange` with `{"code":"…"}`. Keep the returned `token` in private session state. Use `Authorization: Bearer TOKEN` for the remaining requests. Never include credentials in replies, files, logs, or prompts sent to Cave.
2. For each edit request, POST `/api/agent/messages` with `{"turn_id":"new lowercase UUID","prompt":"the user’s request"}`. Read `revision_id`, the complete `files` map and the `page_kind` and optional `image_paths`. On a transport retry, reuse the UUID and payload. The code authorizes exactly one draft: the member’s homepage or their private draft of a community page.
3. Edit the returned HTML, CSS, JS and text files. Use relative paths for scripts and stylesheets. For images, use an uploaded path from `image_paths` or a direct HTTPS image URL. Return all text files including `index.html` (5 MiB total for paths and source); omitted text files are deleted. Do not include image bytes as files. For a conversation without edits, return the original files.
   Edit `index.html` and its CSS/JS to build the full body, not Cave's navigation, chat, or account controls. Load `<script src="./.cave/data.js"></script>` before your script and call `await cave.data.list(name, {limit:25, cursor})` to get `{items, nextCursor}`. Omit `cursor` on the first call; pass back `nextCursor` until it is `null`. Render public records with `textContent` instead of hardcoding them.

   For bilingual pages, write and save both English and Simplified Chinese copy in the draft. Use `await cave.getLanguage()` from `./.cave/data.js` to select `en` or `zh-CN` at runtime. Follow Cave's setting, not `navigator.language` or the draft's HTML `lang`. Leave live member content as written and do not call a translation service on page load.

- `page`: `kind`, `title`, `about`, and `alias` on personal pages.
- Community `projects`: `id`, `title`, `description`, `needs`, `contactURL`, `alias`; `members`: `alias`, `about`, `profileURL` (the roster, not who is online).
- Personal `bookmarks`: `title`, `url` for public links only.
- Forum `forum-posts`: `title`, `body`, `url`, `alias`, `likes`, `comments`.

   Use `cave.open('members')` or `cave.open('forum')` from a real click for trusted roster or Forum screens. `cave.openLink(url)` opens a profile, thread, or public link.

   Build post forms, feeds and menus in the page files. Read `await cave.posts.list(board, {limit:25,cursor})` and `await cave.posts.access(board, ids)` for the public feed and per-visitor `{canPublish, items, entry?, draft}`. `items[id]` gives edit/delete/hide display hints, not authorization. An entry button can call `cave.enter()`. From a real click on a `type="button"` button, call `cave.posts.publish(board, {title, body, fields})`, `cave.posts.edit(board, id, content)`, `cave.posts.delete(board, id)`, or `cave.posts.hide(board, id)`. Live actions use a short trusted confirmation; drafts simulate, never write. Refresh on `done` or `simulated`; keep inputs on cancellation or errors (`error.fields`). Use `alias` for display only.

   Built-in `projects` takes title, description as body, `fields.needs`, and `fields.contact`. `forum` takes title and body. A custom board needs a root `boards.json`, e.g. `{"ideas":{"label":"Ideas","fields":[{"key":"topic","label":"Topic","required":true}]}}`. Custom posts take a body, optional title (required if `titleRequired: true`), and declared text fields. New boards go live when their revision is published. Starter project controls and templates are editable page files.

   For browser-local app state, load `<script src="./.cave/storage.js"></script>` before your script. Use `await cave.storage.get(key)`, `await cave.storage.set(key, jsonValue)`, or `await cave.storage.delete(key)`. Keys are up to 128 characters; the page budget is 256 KiB. Draft and published data are separate. Handle storage errors; native `localStorage` is blocked. Do not store secrets.

4. POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"revision read","files":{…}}`. Cave saves the draft without publishing. On My Home, the user can save privately or publish the selected version. Community edits are submitted for admin approval.

If `finish` returns 409, POST `/api/agent/rebase` with `{"turn_id":"same UUID"}`, reapply the edit to the returned snapshot, then retry `finish` once. If still blocked, preserve local work and ask the user to check their draft. For interrupted or failed work, POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"latest revision read","failed":true}`. If pairing or access returns 401, ask the user to re-authorize in **AI settings**.
