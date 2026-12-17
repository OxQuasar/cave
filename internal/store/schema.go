package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Migrate installs the schema once, serialized across app instances.
func (s *Store) Migrate(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(8675916045829061)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS cave_schema_migrations (version integer PRIMARY KEY)`); err != nil {
			return err
		}
		for i, migration := range [][]string{schemaV1, nil, schemaV3, schemaV4, schemaV5, schemaV6, schemaV7, schemaV8, schemaV9, schemaV10, schemaV11, schemaV12, schemaV13, schemaV14, schemaV15, schemaV16, schemaV17, schemaV18, schemaV19, schemaV20, schemaV21, schemaV22, schemaV23, schemaV24, schemaV25, schemaV26, schemaV27, schemaV28, nil, schemaV30, schemaV31, schemaV32, nil, schemaV34, schemaV35, schemaV36, schemaV37, schemaV38, nil, schemaV40, schemaV41, schemaV42, schemaV43, schemaV44, schemaV45, schemaV46, schemaV47, schemaV48, schemaV49, schemaV50, schemaV51} {
			version := i + 1
			if version == pageBodySchemaVersion {
				if err := migratePageBodies(ctx, tx); err != nil {
					return err
				}
				continue
			}
			if version == projectUISchemaVersion {
				if err := migrateProjectUI(ctx, tx); err != nil {
					return err
				}
				continue
			}
			var applied bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cave_schema_migrations WHERE version = $1)`, version).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			if version == forumThemeSchemaVersion {
				if err := migrateForumTheme(ctx, tx); err != nil {
					return fmt.Errorf("migration %d, forum theme: %w", version, err)
				}
			}
			if version == publicURLSchemaVersion {
				if err := lockCommunityNames(ctx, tx); err != nil {
					return err
				}
			}
			for n, statement := range migration {
				if _, err := tx.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("migration %d, statement %d: %w", version, n+1, err)
				}
			}
			if version == publicURLSchemaVersion {
				if err := migrateLibraryURLs(ctx, tx); err != nil {
					return fmt.Errorf("migration %d, Library URLs: %w", version, err)
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO cave_schema_migrations(version) VALUES ($1)`, version); err != nil {
				return err
			}
		}
		return nil
	})
}

var schemaV1 = []string{
	`CREATE TABLE users (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		email text NOT NULL UNIQUE CHECK (email <> '')
	)`,
	`CREATE TABLE login_tokens (
		token_hash bytea PRIMARY KEY,
		email text NOT NULL,
		expires_at timestamptz NOT NULL
	)`,
	`CREATE TABLE sessions (
		session_hash bytea PRIMARY KEY,
		user_id uuid NOT NULL REFERENCES users(id),
		expires_at timestamptz NOT NULL
	)`,
	`CREATE TABLE pages (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		slug text NOT NULL UNIQUE,
		title text NOT NULL,
		kind text NOT NULL CHECK (kind IN ('personal', 'shared')),
		owner_id uuid UNIQUE REFERENCES users(id),
		live_id uuid NOT NULL,
		CHECK ((kind = 'personal') = (owner_id IS NOT NULL))
	)`,
	`CREATE TABLE revisions (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id),
		author_id uuid REFERENCES users(id),
		files jsonb NOT NULL CHECK (jsonb_typeof(files) = 'object' AND files ? 'index.html'),
		UNIQUE (page_id, id)
	)`,
	`ALTER TABLE pages ADD FOREIGN KEY (id, live_id) REFERENCES revisions(page_id, id) DEFERRABLE INITIALLY DEFERRED`,
	`CREATE TABLE seed_admins (
		page_id uuid NOT NULL REFERENCES pages(id),
		email text NOT NULL,
		PRIMARY KEY (email, page_id)
	)`,
	`CREATE TABLE page_admins (
		page_id uuid NOT NULL REFERENCES pages(id),
		user_id uuid NOT NULL REFERENCES users(id),
		PRIMARY KEY (page_id, user_id)
	)`,
	`CREATE TABLE projects (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id),
		author_id uuid NOT NULL REFERENCES users(id),
		title text NOT NULL,
		description text NOT NULL,
		needs text NOT NULL,
		contact text NOT NULL,
		hidden boolean NOT NULL DEFAULT false,
		created_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`,
	`CREATE INDEX projects_by_page ON projects (page_id, created_at, id)`,
	`CREATE TABLE drafts (
		page_id uuid NOT NULL REFERENCES pages(id),
		user_id uuid NOT NULL REFERENCES users(id),
		base_id uuid NOT NULL,
		head_id uuid NOT NULL,
		PRIMARY KEY (page_id, user_id),
		FOREIGN KEY (page_id, base_id) REFERENCES revisions(page_id, id),
		FOREIGN KEY (page_id, head_id) REFERENCES revisions(page_id, id)
	)`,
	`CREATE TABLE proposals (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id),
		author_id uuid NOT NULL REFERENCES users(id),
		base_id uuid NOT NULL,
		candidate_id uuid NOT NULL,
		status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		FOREIGN KEY (page_id, base_id) REFERENCES revisions(page_id, id),
		FOREIGN KEY (page_id, candidate_id) REFERENCES revisions(page_id, id),
		CHECK (base_id <> candidate_id)
	)`,
	`CREATE INDEX proposals_by_page ON proposals (page_id, created_at, id)`,
	`CREATE UNIQUE INDEX proposals_pending_revision ON proposals (page_id, author_id, base_id, candidate_id) WHERE status = 'pending'`,
	`CREATE TABLE threads (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		user_id uuid NOT NULL REFERENCES users(id),
		page_id uuid NOT NULL REFERENCES pages(id),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`,
	`CREATE INDEX threads_by_user_page ON threads (user_id, page_id, created_at, id)`,
	`CREATE TABLE messages (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		thread_id uuid NOT NULL REFERENCES threads(id),
		role text NOT NULL CHECK (role <> ''),
		content text NOT NULL
	)`,
	`CREATE INDEX messages_by_thread ON messages (thread_id, id)`,
	`CREATE TABLE event_budget (
		singleton boolean PRIMARY KEY CHECK (singleton),
		currency text CHECK (currency <> '')
	)`,
	`INSERT INTO event_budget(singleton) VALUES (true)`,
	`CREATE TABLE budget_reservations (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		user_id uuid NOT NULL REFERENCES users(id),
		profile text NOT NULL CHECK (profile <> ''),
		reserved_units bigint NOT NULL CHECK (reserved_units >= 0),
		actual_units bigint CHECK (actual_units >= 0)
	)`,
}

// Version 2 is reserved for the retired ChatGPT installation migration.
// IF NOT EXISTS also supports databases that ran the standalone agent branch.
var schemaV3 = []string{
	`CREATE TABLE IF NOT EXISTS agent_connections (
		page_id uuid PRIMARY KEY REFERENCES pages(id),
		pair_hash bytea UNIQUE,
		token_hash bytea UNIQUE,
		expires_at timestamptz NOT NULL,
		CHECK ((pair_hash IS NULL) <> (token_hash IS NULL))
	)`,
	`CREATE TABLE IF NOT EXISTS agent_events (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		page_id uuid NOT NULL,
		turn_id uuid NOT NULL,
		kind text NOT NULL CHECK (kind IN ('message', 'complete', 'failed')),
		revision_id uuid NOT NULL,
		edit_base_id uuid,
		prompt_hash bytea,
		FOREIGN KEY (page_id, edit_base_id) REFERENCES revisions(page_id, id),
		FOREIGN KEY (page_id, revision_id) REFERENCES revisions(page_id, id),
		UNIQUE (page_id, turn_id, kind)
	)`,
	`ALTER TABLE agent_events ADD COLUMN IF NOT EXISTS prompt_hash bytea`,
	`CREATE INDEX IF NOT EXISTS agent_events_by_page ON agent_events (page_id, id)`,
}

var schemaV4 = []string{
	`CREATE TABLE page_images (
		page_id uuid NOT NULL REFERENCES pages(id),
		name text NOT NULL,
		mime text NOT NULL CHECK (mime IN ('image/png', 'image/jpeg', 'image/gif')),
		body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 2097152),
		PRIMARY KEY (page_id, name)
	)`,
	`CREATE TABLE revision_images (
		page_id uuid NOT NULL,
		revision_id uuid NOT NULL,
		name text NOT NULL,
		PRIMARY KEY (page_id, revision_id, name),
		FOREIGN KEY (page_id, revision_id) REFERENCES revisions(page_id, id),
		FOREIGN KEY (page_id, name) REFERENCES page_images(page_id, name)
	)`,
}

var schemaV5 = []string{
	`ALTER TABLE users ADD COLUMN alias text NOT NULL DEFAULT '' CHECK (char_length(alias) <= 32)`,
	`CREATE TABLE forum_posts (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id),
		author_id uuid NOT NULL REFERENCES users(id),
		title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 120),
		body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 2500),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		hidden boolean NOT NULL DEFAULT false
	)`,
	`CREATE INDEX forum_posts_visible ON forum_posts (page_id, created_at DESC, id DESC) WHERE NOT hidden`,
	`CREATE TABLE forum_comments (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		post_id uuid NOT NULL REFERENCES forum_posts(id),
		author_id uuid NOT NULL REFERENCES users(id),
		body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 2000),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		hidden boolean NOT NULL DEFAULT false
	)`,
	`CREATE INDEX forum_comments_visible ON forum_comments (post_id, created_at DESC, id DESC) WHERE NOT hidden`,
	`CREATE TABLE forum_likes (
		post_id uuid NOT NULL REFERENCES forum_posts(id),
		user_id uuid NOT NULL REFERENCES users(id),
		PRIMARY KEY (post_id, user_id)
	)`,
}

var schemaV6 = []string{
	`ALTER TABLE users ADD COLUMN approved boolean NOT NULL DEFAULT false`,
	`UPDATE users SET approved = true`,
	`CREATE TABLE root_admin_emails (email text PRIMARY KEY CHECK (email <> ''))`,
	`CREATE TABLE entry_applications (
		user_id uuid PRIMARY KEY REFERENCES users(id),
		alias text NOT NULL CHECK (char_length(alias) BETWEEN 1 AND 32),
		intro text NOT NULL CHECK (char_length(intro) BETWEEN 1 AND 500),
		lang text NOT NULL CHECK (lang IN ('en', 'zh-CN')),
		status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'declined')),
		submitted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		reviewed_by uuid REFERENCES users(id),
		reviewed_at timestamptz,
		mail_attempt_at timestamptz,
		mail_sent_at timestamptz
	)`,
	`CREATE INDEX entry_pending ON entry_applications (submitted_at, user_id) WHERE status = 'pending'`,
	`CREATE INDEX entry_unsent ON entry_applications (submitted_at, user_id) WHERE status = 'approved' AND mail_sent_at IS NULL`,
}

var schemaV7 = []string{
	`ALTER TABLE users ADD COLUMN about_me text NOT NULL DEFAULT '' CHECK (char_length(about_me) <= 500)`,
	// Older applications told users their intro was private. Do not publish it.
	`ALTER TABLE entry_applications ADD COLUMN publish_intro boolean NOT NULL DEFAULT false`,
}

const hackerHouseAbout = "Share a project, ask for help, or find collaborators."

var schemaV8 = []string{
	`ALTER TABLE pages ADD COLUMN about text NOT NULL DEFAULT '' CHECK (char_length(about) <= 280)`,
	`UPDATE pages SET about = '` + hackerHouseAbout + `' WHERE slug = 'hacker-house' AND kind = 'shared'`,
}

// Version 9 replaces the paid-provider budget ledger, which was never enabled,
// with a per-call token log. Rows attribute usage to a user, chat and
// credential source (e.g. "openai-key", "codex", "anthropic-key", "demo").
var schemaV9 = []string{
	`DROP TABLE IF EXISTS budget_reservations`,
	`DROP TABLE IF EXISTS event_budget`,
	`CREATE TABLE ai_usage (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		user_id uuid NOT NULL REFERENCES users(id),
		thread_id uuid NOT NULL REFERENCES threads(id),
		source text NOT NULL CHECK (source <> ''),
		model text NOT NULL,
		input_tokens bigint NOT NULL CHECK (input_tokens >= 0),
		cache_read_tokens bigint NOT NULL CHECK (cache_read_tokens >= 0),
		cache_write_tokens bigint NOT NULL CHECK (cache_write_tokens >= 0),
		output_tokens bigint NOT NULL CHECK (output_tokens >= 0),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`,
	`CREATE INDEX ai_usage_by_thread ON ai_usage (thread_id, id)`,
	`CREATE INDEX ai_usage_by_user ON ai_usage (user_id, created_at)`,
}

// Members a root admin allows to chat on Cave's shared AI account.
var schemaV10 = []string{
	`CREATE TABLE shared_ai_members (
		user_id uuid PRIMARY KEY REFERENCES users(id),
		granted_by uuid NOT NULL REFERENCES users(id),
		granted_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`,
}

// Each member's model per credential kind, and site settings such as the
// shared account's model.
var schemaV11 = []string{
	`CREATE TABLE ai_model_choices (
		user_id uuid NOT NULL REFERENCES users(id),
		source text NOT NULL CHECK (source <> ''),
		model text NOT NULL CHECK (model <> ''),
		PRIMARY KEY (user_id, source)
	)`,
	`CREATE TABLE site_settings (
		key text PRIMARY KEY,
		value text NOT NULL
	)`,
}

// Per-member monthly token caps on the shared account. NULL uses the site
// default in site_settings.
var schemaV12 = []string{
	`ALTER TABLE shared_ai_members ADD COLUMN monthly_cap bigint CHECK (monthly_cap > 0)`,
}

// Shared-account caps count per UTC week (from Monday) instead of per month.
var schemaV13 = []string{
	`ALTER TABLE shared_ai_members RENAME COLUMN monthly_cap TO weekly_cap`,
	`UPDATE site_settings SET key = 'shared_ai_weekly_cap' WHERE key = 'shared_ai_monthly_cap'`,
}

// Community deletion. All admins agree, then every member has a week to step
// up as an admin; if no one does, the page becomes kind 'deleted', which every
// shared-page check already refuses. Notifications with no user_id reach every
// approved member; users.notifications_seen is each member's read watermark.
var schemaV14 = []string{
	`ALTER TABLE pages DROP CONSTRAINT pages_kind_check`,
	`ALTER TABLE pages ADD CONSTRAINT pages_kind_check CHECK (kind IN ('personal', 'shared', 'deleted'))`,
	`ALTER TABLE pages ADD COLUMN deleted_at timestamptz`,
	`CREATE TABLE page_deletions (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id),
		proposed_by uuid NOT NULL REFERENCES users(id),
		status text NOT NULL DEFAULT 'voting' CHECK (status IN ('voting', 'open', 'rejected', 'rescued', 'deleted')),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		closes_at timestamptz,
		settled_at timestamptz,
		CHECK ((status IN ('voting', 'rejected')) = (closes_at IS NULL))
	)`,
	`CREATE UNIQUE INDEX page_deletions_active ON page_deletions (page_id) WHERE status IN ('voting', 'open')`,
	`CREATE INDEX page_deletions_due ON page_deletions (closes_at) WHERE status = 'open'`,
	`CREATE TABLE deletion_agreements (
		deletion_id uuid NOT NULL REFERENCES page_deletions(id),
		user_id uuid NOT NULL REFERENCES users(id),
		PRIMARY KEY (deletion_id, user_id)
	)`,
	`CREATE TABLE deletion_volunteers (
		deletion_id uuid NOT NULL REFERENCES page_deletions(id),
		user_id uuid NOT NULL REFERENCES users(id),
		PRIMARY KEY (deletion_id, user_id)
	)`,
	`CREATE TABLE notifications (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		user_id uuid REFERENCES users(id),
		kind text NOT NULL CHECK (kind <> ''),
		actor_id uuid REFERENCES users(id),
		deletion_id uuid REFERENCES page_deletions(id),
		response text,
		created_at timestamptz NOT NULL DEFAULT clock_timestamp()
	)`,
	`CREATE INDEX notifications_by_user ON notifications (user_id, id)`,
	`ALTER TABLE users ADD COLUMN notifications_seen bigint NOT NULL DEFAULT 0`,
}

var schemaV15 = []string{
	`CREATE TABLE community_creation_quota (
		user_id uuid PRIMARY KEY REFERENCES users(id),
		week_start timestamptz NOT NULL,
		used integer NOT NULL CHECK (used > 0)
	)`,
}

var schemaV16 = []string{
	`ALTER TABLE drafts ADD COLUMN ai_undo_id uuid, ADD COLUMN ai_undo_epoch bigint NOT NULL DEFAULT 0`,
	`ALTER TABLE drafts ADD FOREIGN KEY (page_id, ai_undo_id) REFERENCES revisions(page_id, id)`,
	`CREATE TABLE web_search_quota (
		-- Site-wide reservations and member reservations share a transaction.
		scope text PRIMARY KEY,
		utc_day date NOT NULL,
		used integer NOT NULL CHECK (used > 0)
	)`,
}

var schemaV17 = []string{
	`CREATE TABLE bookmarks (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		url text NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
		title text NOT NULL DEFAULT '' CHECK (length(title) <= 120),
		public boolean NOT NULL DEFAULT false
	)`,
	`CREATE INDEX bookmarks_by_user ON bookmarks (user_id, id DESC)`,
}

var schemaV18 = []string{
	`CREATE TABLE direct_messages (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		sender_id uuid NOT NULL REFERENCES users(id),
		recipient_id uuid NOT NULL REFERENCES users(id),
		body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 2000),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		read_at timestamptz,
		CHECK (sender_id <> recipient_id)
	)`,
	`CREATE INDEX direct_messages_sent ON direct_messages (sender_id, recipient_id, id DESC)`,
	`CREATE INDEX direct_messages_received ON direct_messages (recipient_id, sender_id, id DESC)`,
	`CREATE INDEX direct_messages_rate ON direct_messages (sender_id, created_at)`,
}

var schemaV19 = []string{
	`ALTER TABLE agent_connections ADD COLUMN user_id uuid REFERENCES users(id)`,
	`UPDATE agent_connections c SET user_id = p.owner_id FROM pages p WHERE p.id = c.page_id`,
	`ALTER TABLE agent_connections ALTER COLUMN user_id SET NOT NULL,
		DROP CONSTRAINT agent_connections_pkey, ADD PRIMARY KEY (page_id, user_id)`,
	`ALTER TABLE agent_events ADD COLUMN user_id uuid REFERENCES users(id)`,
	`UPDATE agent_events e SET user_id = p.owner_id FROM pages p WHERE p.id = e.page_id`,
	`ALTER TABLE agent_events ALTER COLUMN user_id SET NOT NULL,
		DROP CONSTRAINT agent_events_page_id_turn_id_kind_key, ADD UNIQUE (page_id, user_id, turn_id, kind)`,
	`DROP INDEX agent_events_by_page`,
	`CREATE INDEX agent_events_by_draft ON agent_events (page_id, user_id, id)`,
}

var schemaV20 = []string{
	`CREATE TABLE remembered_deepseek_keys (
		user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		version uuid NOT NULL DEFAULT gen_random_uuid(),
		ciphertext bytea NOT NULL
	)`,
}

var schemaV21 = []string{
	`ALTER TABLE remembered_deepseek_keys RENAME TO remembered_ai_credentials`,
	`ALTER TABLE remembered_ai_credentials
		ADD COLUMN kind text NOT NULL DEFAULT 'deepseek-key' CHECK (kind IN ('openai-key', 'anthropic-key', 'deepseek-key', 'codex')),
		ADD COLUMN expires_at timestamptz,
		ADD CHECK ((kind = 'codex') = (expires_at IS NOT NULL))`,
	`ALTER TABLE remembered_ai_credentials ALTER COLUMN kind DROP DEFAULT`,
}

var schemaV22 = []string{
	`CREATE TABLE page_members (
		page_id uuid NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
		user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		PRIMARY KEY (page_id, user_id)
	)`,
}

var schemaV23 = []string{
	`ALTER TABLE pages ADD COLUMN creator_id uuid REFERENCES users(id)`,
	// On an existing Hacker House, only a single, still-active seed admin
	// is a reliable founder. Do not guess from edit or voting history.
	`UPDATE pages p SET creator_id = u.id
		FROM seed_admins s JOIN users u ON u.email = s.email AND u.approved
		JOIN page_admins a ON a.page_id = s.page_id AND a.user_id = u.id
		WHERE p.id = s.page_id AND p.slug = 'hacker-house' AND p.kind = 'shared'
		AND NOT EXISTS (SELECT 1 FROM seed_admins other WHERE other.page_id = p.id AND other.email <> s.email)`,
}

var schemaV24 = []string{
	`ALTER TABLE users ADD COLUMN suspended boolean NOT NULL DEFAULT false`,
	`ALTER TABLE shared_ai_members ALTER COLUMN granted_by DROP NOT NULL`,
	// NULL granted_by denotes a grant from the admission policy, not an admin.
	`INSERT INTO site_settings (key, value) VALUES ('shared_ai_auto_grant', 'yes') ON CONFLICT DO NOTHING`,
}

var schemaV25 = []string{
	// No backfill: every existing personal save remains private.
	`ALTER TABLE pages ADD COLUMN published_id uuid,
		ADD FOREIGN KEY (id, published_id) REFERENCES revisions(page_id, id),
		ADD CHECK (published_id IS NULL OR kind = 'personal')`,
}

var schemaV26 = []string{
	`ALTER TABLE threads ADD COLUMN context_summary text NOT NULL DEFAULT '',
		ADD COLUMN summarized_through bigint NOT NULL DEFAULT 0,
		ADD COLUMN context_input bigint NOT NULL DEFAULT 0`,
}

var schemaV27 = []string{
	// Checked by default in the signup form, but never backfilled for existing accounts.
	`ALTER TABLE users ADD COLUMN share_email boolean NOT NULL DEFAULT false`,
}

var schemaV28 = []string{
	// Retain the thread key for token accounting after deleting its transcript.
	`ALTER TABLE threads ADD COLUMN deleted boolean NOT NULL DEFAULT false`,
}

var schemaV30 = []string{
	// Rows from before v30 have no run boundary; don't guess one from timestamps.
	`ALTER TABLE ai_usage ADD COLUMN run_new_tokens bigint CHECK (run_new_tokens >= 0)`,
}

var schemaV31 = []string{
	`CREATE TABLE proposal_likes (
		proposal_id uuid NOT NULL REFERENCES proposals(id) ON DELETE CASCADE,
		user_id uuid NOT NULL REFERENCES users(id),
		PRIMARY KEY (proposal_id, user_id)
	)`,
	`CREATE TABLE proposal_comments (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		proposal_id uuid NOT NULL REFERENCES proposals(id) ON DELETE CASCADE,
		author_id uuid NOT NULL REFERENCES users(id),
		body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 2000),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		hidden boolean NOT NULL DEFAULT false
	)`,
	`CREATE INDEX proposal_comments_visible ON proposal_comments (proposal_id, created_at DESC, id DESC) WHERE NOT hidden`,
}

var schemaV32 = []string{
	`CREATE TABLE page_posts (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		page_id uuid NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
		board text NOT NULL CHECK (board ~ '^[a-z][a-z0-9-]{0,31}$' AND board NOT IN ('projects', 'forum')),
		author_id uuid NOT NULL REFERENCES users(id),
		content jsonb NOT NULL CHECK (jsonb_typeof(content) = 'object'),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		hidden boolean NOT NULL DEFAULT false
	)`,
	`CREATE INDEX page_posts_visible ON page_posts (page_id, board, created_at DESC, id DESC) WHERE NOT hidden`,
	`CREATE INDEX page_posts_rate ON page_posts (author_id, created_at DESC)`,
}

var schemaV34 = []string{
	`ALTER TABLE proposals DROP CONSTRAINT proposals_status_check`,
	`ALTER TABLE proposals ADD CONSTRAINT proposals_status_check CHECK (status IN ('pending', 'approved', 'rejected', 'superseded'))`,
	// Preserve links, revisions and discussion for older duplicate proposals.
	`WITH ranked AS (
		SELECT id, row_number() OVER (PARTITION BY page_id, author_id ORDER BY created_at DESC, id DESC) AS position
		FROM proposals WHERE status = 'pending'
	) UPDATE proposals p SET status = 'superseded' FROM ranked r WHERE p.id = r.id AND r.position > 1`,
	`DROP INDEX proposals_pending_revision`,
	`CREATE UNIQUE INDEX proposals_pending_draft ON proposals (page_id, author_id) WHERE status = 'pending'`,
	`ALTER TABLE proposals ADD COLUMN updated_at timestamptz`,
}

var schemaV35 = []string{
	`ALTER TABLE pages ADD COLUMN open_join boolean NOT NULL DEFAULT true`,
	`ALTER TABLE notifications ADD COLUMN community_id uuid REFERENCES pages(id),
		ADD CHECK ((kind = 'community-invite') = (community_id IS NOT NULL)),
		ADD CHECK (kind <> 'community-invite' OR (user_id IS NOT NULL AND actor_id IS NOT NULL
			AND actor_id <> user_id AND deletion_id IS NULL AND (response IS NULL OR response IN ('accepted', 'declined'))))`,
	`CREATE UNIQUE INDEX community_invites_pending ON notifications (user_id, community_id)
		WHERE kind = 'community-invite' AND response IS NULL`,
}

var schemaV36 = []string{
	`ALTER TABLE users ADD COLUMN password_hash bytea`,
	// Old links granted a full session; they cannot carry over to either new purpose.
	`DELETE FROM login_tokens`,
	`ALTER TABLE login_tokens RENAME TO account_email_tokens`,
	`ALTER TABLE account_email_tokens ADD COLUMN purpose text NOT NULL CHECK (purpose IN ('signup', 'reset'))`,
	`CREATE INDEX account_email_tokens_expiry ON account_email_tokens (expires_at)`,
}

var schemaV37 = []string{
	`ALTER TABLE sessions ADD COLUMN last_visible_at timestamptz`,
}

var schemaV38 = []string{
	`ALTER TABLE drafts ADD COLUMN saved_id uuid, ADD COLUMN saved_base_id uuid,
		ADD FOREIGN KEY (page_id, saved_id) REFERENCES revisions(page_id, id),
		ADD FOREIGN KEY (page_id, saved_base_id) REFERENCES revisions(page_id, id),
		ADD CHECK ((saved_id IS NULL AND saved_base_id IS NULL) OR
			(saved_id IS NOT NULL AND saved_base_id IS NOT NULL AND saved_id <> saved_base_id))`,
}

var schemaV40 = []string{
	`ALTER TABLE proposals ADD COLUMN removed_at timestamptz,
		ADD CHECK (removed_at IS NULL OR status IN ('approved', 'rejected'))`,
}

var schemaV41 = []string{
	`ALTER TABLE pages DROP CONSTRAINT pages_kind_check,
		ADD CONSTRAINT pages_kind_check CHECK (kind IN ('personal', 'shared', 'deleted', 'system')),
		ALTER COLUMN live_id DROP NOT NULL,
		ADD CONSTRAINT pages_live_kind_check CHECK ((kind = 'system') = (live_id IS NULL))`,
	// Keep the page ID used by Forum posts and moderator grants.
	`UPDATE pages SET kind = 'system', live_id = NULL WHERE slug = '` + ForumSlug + `' AND kind = 'shared'`,
}

var schemaV42 = []string{
	// "projects" can now be a custom board. Do not rewrite the old projects table or page revisions.
	`ALTER TABLE page_posts DROP CONSTRAINT page_posts_board_check,
		ADD CONSTRAINT page_posts_board_check CHECK (board ~ '^[a-z][a-z0-9-]{0,31}$' AND board <> 'forum')`,
}

var schemaV43 = []string{
	// Previously issued credentials retain their original expiry.
	`ALTER TABLE agent_connections DROP CONSTRAINT agent_connections_pkey,
		ADD COLUMN id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		ADD COLUMN created_at timestamptz,
		ALTER COLUMN expires_at DROP NOT NULL,
		ADD CHECK (pair_hash IS NULL OR expires_at IS NOT NULL)`,
	`UPDATE agent_connections SET created_at = expires_at - CASE WHEN pair_hash IS NULL THEN interval '24 hours' ELSE interval '10 minutes' END`,
	`ALTER TABLE agent_connections ALTER COLUMN created_at SET NOT NULL, ALTER COLUMN created_at SET DEFAULT now()`,
	`CREATE INDEX agent_connections_by_draft ON agent_connections (user_id, page_id)`,
	// Keep events after revocation. Only the still-valid legacy grant can resume its existing turns.
	`ALTER TABLE agent_events ADD COLUMN connection_id uuid`,
	`UPDATE agent_events e SET connection_id=c.id FROM agent_connections c
		WHERE e.page_id=c.page_id AND e.user_id=c.user_id AND c.token_hash IS NOT NULL AND c.expires_at > clock_timestamp()`,
}

var schemaV44 = []string{
	`ALTER TABLE agent_connections ADD COLUMN allow_approve boolean NOT NULL DEFAULT false`,
}

var schemaV45 = []string{
	// Do not give approval-only grants the new submission capability.
	`ALTER TABLE agent_connections ADD COLUMN allow_submit boolean NOT NULL DEFAULT false,
		ADD CHECK (NOT allow_submit OR allow_approve)`,
}

var schemaV46 = []string{
	`ALTER TABLE pages ADD COLUMN parent_id uuid REFERENCES pages(id), ADD COLUMN community_id uuid REFERENCES pages(id),
		ADD CHECK ((parent_id IS NULL) = (community_id IS NULL)),
		ADD CHECK (parent_id IS NULL OR (kind IN ('shared','deleted') AND parent_id <> id AND community_id <> id))`,
	`CREATE INDEX pages_by_parent ON pages (parent_id) WHERE parent_id IS NOT NULL`,
	`CREATE INDEX pages_by_community ON pages (community_id) WHERE community_id IS NOT NULL`,
	`CREATE UNIQUE INDEX shared_subpage_names ON pages (parent_id, lower(title)) WHERE parent_id IS NOT NULL AND kind = 'shared'`,
}

var schemaV47 = []string{
	`ALTER TABLE agent_connections ADD COLUMN community_scope boolean NOT NULL DEFAULT false,
		ADD COLUMN allow_create_subpage boolean NOT NULL DEFAULT false,
		ADD CHECK (NOT allow_create_subpage OR community_scope),
		ADD CHECK (NOT community_scope OR (NOT allow_approve AND NOT allow_submit))`,
	// Earlier grants could only use one page, where the existing event key
	// already prevented duplicates. A community grant must pin its turn too.
	`CREATE UNIQUE INDEX agent_message_turn_by_connection ON agent_events (connection_id, turn_id)
		WHERE connection_id IS NOT NULL AND kind = 'message'`,
}

var schemaV48 = []string{
	// pages_check3 is v46's subpage kind/identity check. The other v46
	// check still couples parent_id and community_id.
	`ALTER TABLE pages DROP CONSTRAINT pages_kind_check, DROP CONSTRAINT pages_check3,
		ADD COLUMN unpublished_owner_id uuid REFERENCES users(id),
		ADD CONSTRAINT pages_kind_check CHECK (kind IN ('personal','shared','deleted','system','unpublished')),
		ADD CONSTRAINT pages_subpage_kind_check CHECK (parent_id IS NULL OR
			(kind IN ('shared','deleted','unpublished') AND parent_id <> id AND community_id <> id)),
		ADD CONSTRAINT pages_unpublished_owner_check CHECK (
			(kind <> 'unpublished' OR unpublished_owner_id IS NOT NULL) AND
			(unpublished_owner_id IS NULL OR (kind IN ('unpublished','deleted') AND parent_id IS NOT NULL)))`,
	`DROP INDEX shared_subpage_names`,
	`CREATE UNIQUE INDEX unpublished_subpage_names ON pages (parent_id, unpublished_owner_id, lower(title))
		WHERE kind = 'unpublished'`,
	`CREATE TABLE agent_subpage_requests (
		connection_id uuid NOT NULL REFERENCES agent_connections(id) ON DELETE CASCADE,
		request_id uuid NOT NULL,
		child_id uuid NOT NULL REFERENCES pages(id),
		name text NOT NULL,
		PRIMARY KEY (connection_id, request_id)
	)`,
}

var schemaV49 = []string{
	// Replace v47's draft-only restriction without touching existing grants.
	// Exact-page grants may still have approval without submission.
	`ALTER TABLE agent_connections DROP CONSTRAINT agent_connections_check4,
		ADD CONSTRAINT agent_connections_community_publish_flags_check
		CHECK (NOT community_scope OR allow_approve = allow_submit)`,
}

var schemaV51 = []string{
	// A preference is not a route or reservation. Retain it after publication
	// so an agent creation retry can still match the original request.
	`ALTER TABLE pages ADD COLUMN requested_url_slug text NOT NULL DEFAULT ''
		CHECK (requested_url_slug = '' OR parent_id IS NOT NULL)`,
}
