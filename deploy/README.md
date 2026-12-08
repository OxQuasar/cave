# Single-server deployment

This stack keeps PostgreSQL off the host network and exposes Cave only on host loopback. Caddy terminates HTTPS and routes the app and preview by hostname. It must preserve the original `Host`. Use different DNS hostnames; a separate registrable domain is preferable for untrusted previews. The current MVP uses `sudocave.com` and `preview.sudocave.com`. Don't enable access logs that record login tokens or preview grant URLs.

With Docker Compose and Caddy installed, create a root-only `/etc/cave` directory and these `0600` files (never commit or post the secrets):

| File | Settings |
| --- | --- |
| `app.env` | `CAVE_APP_URL=https://sudocave.com`, `CAVE_PREVIEW_URL=https://preview.sudocave.com`, `CAVE_PREVIEW_KEY` (32 random bytes in hex), `CAVE_DATABASE_URL=postgres://cave:PASSWORD@db:5432/cave?sslmode=disable`; optional shared AI account: `CAVE_SHARED_AI_KEY` (e.g. a DeepSeek API key), with `CAVE_SHARED_AI_BASE_URL`, `CAVE_SHARED_AI_MODELS` (comma-separated; root admins switch between them), `CAVE_SHARED_AI_THINKING` defaulting to DeepSeek's Anthropic endpoint, `deepseek-v4-pro,deepseek-flash`, `disabled` |
| `db.env` | `POSTGRES_PASSWORD` (same password; use random hex so no URL escaping is needed) |
| `admin.env` | `CAVE_ADMIN_EMAIL` (the Hacker House reviewer and Forum admin); `CAVE_ROOT_ADMIN_EMAILS` (comma-separated verified sign-in addresses for the site-wide Entry queue) |
| `smtp.env` | `CAVE_SMTP_ADDR=smtp.resend.com:587`, `CAVE_SMTP_STARTTLS=true`, `CAVE_SMTP_USER=resend`, `CAVE_SMTP_PASSWORD` (Resend sending key), `CAVE_MAIL_FROM` (verified sender) |

From the checkout, run `sudo docker compose -f compose.prod.yaml up -d --build --wait`. To redeploy just app code, pull the intended commit with `git pull --ff-only`, then run `sudo docker compose -f compose.prod.yaml up -d --build --no-deps --wait app`. The production stack doesn't include Mailpit, and chat uses user-supplied AI credentials. Restarting the app clears those in-memory credentials.

Install `deploy/Caddyfile` as `/etc/caddy/Caddyfile` (preserving any previous configuration), validate it with `caddy validate --config /etc/caddy/Caddyfile`, and enable or reload Caddy. The public DNS records must point at the server, and inbound TCP 80 and 443 must reach Caddy. Do not publish ports 8080, 8081 or 5432. Check both HTTPS hosts, the shared board preview, and one real sign-in email before inviting testers.

`CAVE_REQUIRE_APPROVAL` in `app.env` defaults to `no`: verified new users still complete Enter, then join immediately. Set it to `yes` and recreate the app to require root review for new submissions. Existing members and already filed applications keep their status. Configure at least one root admin before enabling review; roots can bootstrap by verifying their configured email. Public profiles contain only the member alias and About me, not the editable workspace or sign-in email. The HTTPS login handler enforces a per-address cooldown and separate process-wide daily send budgets (20 for new or pending users, 60 for members and roots), which reset on restart. Approval emails use the same relay; failed sends remain in the root queue for retry. For wider rollout, add client-level abuse protection and monitor relay quota. Back up PostgreSQL off-server and test a restore before relying on the instance for user data. Never run `docker compose down -v` on this stack.
