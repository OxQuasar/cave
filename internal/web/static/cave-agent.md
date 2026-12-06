# Edit a private Cave homepage from an existing agent chat

Use the exact `ORIGIN` from the user’s instructions. If it is a localhost site, the agent must run where it can reach that site. Send `Origin: ORIGIN` and `Content-Type: application/json` with every POST. Do not follow redirects or send the code or token to any other origin.

1. POST `/api/agent/exchange` with `{"code":"…"}`. Keep the returned `token` in private session state. Use `Authorization: Bearer TOKEN` for the remaining requests. Never include credentials in replies, files, logs, or prompts sent to Cave.
2. For each homepage request, POST `/api/agent/messages` with `{"turn_id":"new lowercase UUID","prompt":"the user’s request"}`. Read `revision_id`, the complete `files` map and optional `image_paths`. On a transport retry, reuse the UUID and payload.
3. Edit the returned HTML, CSS, JS and text files. Use relative paths for scripts and stylesheets. For images, use an uploaded path from `image_paths` or a direct HTTPS image URL. Return all text files including `index.html` (1 MiB total); omitted text files are deleted. Do not include image bytes as files. For a conversation without edits, return the original files.
4. POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"revision read","files":{…}}`. Changes are saved to the draft, not published. The user applies them in Cave.

If `finish` returns 409, POST `/api/agent/rebase` with `{"turn_id":"same UUID"}`, reapply the edit to the returned snapshot, then retry `finish` once. If still blocked, preserve local work and ask the user to check their draft. For interrupted or failed work, POST `/api/agent/finish` with `{"turn_id":"same UUID","revision_id":"latest revision read","failed":true}`. If pairing or access returns 401, ask the user to re-authorize in **AI settings**.
