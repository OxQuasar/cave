# Single-server deployment

This stack keeps PostgreSQL off the host network and exposes Cave only on host loopback. Caddy terminates HTTPS and routes the app and preview by hostname. It must preserve the original `Host`. Use different DNS hostnames; a separate registrable domain is preferable for untrusted previews. The current MVP uses `sudocave.com` and `preview.sudocave.com`. Don't enable access logs that record login tokens or preview grant URLs.

With Docker Compose and Caddy installed, create a root-only `/etc/cave` directory and these `0600` files (never commit or post the secrets):

| File | Settings |
| --- | --- |
| `app.env` | `CAVE_APP_URL=https://sudocave.com`, `CAVE_PREVIEW_URL=https://preview.sudocave.com`, `CAVE_PREVIEW_KEY` (32 random bytes in hex), `CAVE_DATABASE_URL=postgres://cave:PASSWORD@db:5432/cave?sslmode=disable`; optional shared AI account: `CAVE_SHARED_AI_KEY` (e.g. a DeepSeek API key), with `CAVE_SHARED_AI_BASE_URL`, `CAVE_SHARED_AI_MODELS` (comma-separated; root admins switch between them), `CAVE_SHARED_AI_THINKING` defaulting to DeepSeek's Anthropic endpoint, `deepseek-v4-pro,deepseek-flash`, `disabled` |
| `db.env` | `POSTGRES_PASSWORD` (same password; use random hex so no URL escaping is needed) |
| `admin.env` | `CAVE_ADMIN_EMAIL` (the Hacker House reviewer and Forum admin); `CAVE_ROOT_ADMIN_EMAILS` (comma-separated verified sign-in addresses for the site-wide Entry queue) |
| `smtp.env` | `CAVE_SMTP_ADDR=smtp.resend.com:587`, `CAVE_SMTP_STARTTLS=true`, `CAVE_SMTP_USER=resend`, `CAVE_SMTP_PASSWORD` (Resend sending key), `CAVE_MAIL_FROM` (verified sender) |

From the checkout, run `sudo docker compose -f compose.prod.yaml up -d --build --wait`. To redeploy just app code, pull the intended commit with `git pull --ff-only`, then run `sudo docker compose -f compose.prod.yaml up -d --build --no-deps --wait app`. The production stack doesn't include Mailpit, and chat uses user-supplied AI credentials. Restarting the app clears session-only AI credentials. To enable opt-in **Remember on my account** for the personal API keys and Codex access tokens, set `CAVE_REMEMBERED_KEY_SECRET` in the root-only `app.env` to 32 independently generated random bytes in hex (`openssl rand -hex 32`). Keep it stable across deployments and back it up separately from PostgreSQL. Do not reuse the preview or provider keys. If lost or replaced, previously saved keys cannot be used; members can remove or replace them. Database backups taken before removal may still contain the encrypted copy; revoke the key upstream to invalidate it everywhere.

Schema v21 renames the remembered DeepSeek table and preserves its encrypted rows. A binary-only rollback to a pre-v21 build will break credential lookups; prefer a forward fix. If a downgrade is unavoidable, plan a database rollback as well and preserve a current backup before making changes. Pre-v21 builds cannot read saved OpenAI, Anthropic, or Codex credentials.

Install `deploy/Caddyfile` as `/etc/caddy/Caddyfile` (preserving any previous configuration), validate it with `caddy validate --config /etc/caddy/Caddyfile`, and enable or reload Caddy. The public DNS records must point at the server, and inbound TCP 80 and 443 must reach Caddy. Do not publish ports 8080, 8081 or 5432. Check both HTTPS hosts, the shared board preview, and one real sign-in email before inviting testers.

`CAVE_REQUIRE_APPROVAL` in `app.env` defaults to `no`: verified new users still complete Enter, then join immediately. Set it to `yes` and recreate the app to require root review for new submissions. Existing members and already filed applications keep their status. Configure at least one root admin before enabling review; roots can bootstrap by verifying their configured email. Public profiles never show sign-in email addresses. Approved, signed-in members can reveal an active member’s sign-in email from the Users directory only if that member selected sharing. The Enter checkbox starts checked; migration v27 does not enable sharing for existing accounts. The HTTPS login handler enforces a per-address cooldown and separate process-wide daily send budgets (30 for new or pending users, 70 for members and roots). The budgets reset at midnight UTC or on restart. Approval emails use the same relay; failed sends remain in the root queue for retry. For wider rollout, add client-level abuse protection and monitor relay quota. Back up PostgreSQL off-server and test a restore before relying on the instance for user data. Never run `docker compose down -v` on this stack.

## Launch operations

- Before launch, enable approval on the VPS and uncheck **Automatically allow shared AI for new members** in **My Home → Root admin**. This does not change existing grants. The weekly cap limits each member's recorded shared AI tokens; it is not a spending ceiling or a reservation for simultaneous calls.
- The daily encrypted backup is pulled by Gandiva at 03:30 UTC into `/sda/cave-backups/` and `/sdb/cave-backups/`. Recovery instructions and passphrase locations are in `~/.config/cave-backup/README.md` on Gandiva; a separate secured recovery copy is on Thoth.
- For public content incidents, follow [the moderation procedure](moderation.md).

### VPS disk alert

Install `deploy/disk-alert.py` as `/usr/local/sbin/cave-disk-alert` (root-owned, mode `0755`) and the two `deploy/cave-disk-alert.*` units in `/etc/systemd/system` (root-owned, mode `0644`). Run `sudo systemctl daemon-reload` and `sudo systemctl enable --now cave-disk-alert.timer`. It checks `/` every 15 minutes: warning at 80% used or under 3 GiB free; critical at 90% used or under 1 GiB free. It uses the existing STARTTLS relay to email the configured root admins on a state change and once daily while the problem persists. Errors are visible in `sudo journalctl -u cave-disk-alert.service`.

Use `sudo /usr/local/sbin/cave-disk-alert --check` for a read-only status check. If Docker build cache is the problem, inspect `sudo docker system df` and prune only unused build cache (e.g. `sudo docker buildx prune --force --max-used-space 1gb` on this VPS). Do not prune volumes or remove running containers.
