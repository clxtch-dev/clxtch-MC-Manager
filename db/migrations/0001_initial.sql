-- Copyright (c) 2026 clxtch.dev
\set ON_ERROR_STOP on
BEGIN;
SELECT pg_advisory_xact_lock(635128532026);
CREATE SCHEMA IF NOT EXISTS clxtch;
SET LOCAL search_path = clxtch, pg_catalog;
CREATE TABLE IF NOT EXISTS schema_migrations (
    version integer PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);
SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 1) AS migration_applied \gset
\if :migration_applied
COMMIT;
\quit
\endif

CREATE DOMAIN sha1 AS bytea CHECK (octet_length(VALUE) = 20);
CREATE DOMAIN sha512 AS bytea CHECK (octet_length(VALUE) = 64);
CREATE DOMAIN relative_path AS text CHECK (
    octet_length(VALUE) BETWEEN 1 AND 1024
    AND VALUE !~ '(^|/)(\.{1,2}|)(/|$)'
    AND VALUE !~ '[[:cntrl:]:]'
    AND strpos(VALUE, chr(92)) = 0
);
CREATE TYPE loader AS ENUM ('vanilla','paper','purpur','fabric','forge','neoforge','velocity','bungeecord');
CREATE TYPE update_policy AS ENUM ('patch_minor','all_compatible','notify_only','pinned');
CREATE TYPE artifact_kind AS ENUM ('core','mod','plugin','datapack','world','modpack');
CREATE TYPE artifact_source AS ENUM ('mojang','paper','purpur','fabric','forge','neoforge','velocity',
    'bungeecord','modrinth','hangar','curseforge','upload','url');
CREATE TYPE server_state AS ENUM ('provisioning','stopped','starting','running','stopping','sleeping','failed','unknown','deleting');
CREATE TYPE work_state AS ENUM ('queued','running','succeeded','failed','cancelled');
CREATE TYPE update_stage AS ENUM ('planned','staged','warning','stopped','snapshotted','activated',
    'checking','committed','rolling_back','rolled_back','failed','restore_failed','no_changes');

CREATE TABLE users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email text NOT NULL CHECK (length(email) BETWEEN 3 AND 320),
    password_hash text NOT NULL CHECK (password_hash LIKE '$argon2id$%'),
    platform_admin boolean NOT NULL DEFAULT false,
    disabled_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_ci ON users (lower(email));

CREATE TABLE sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (expires_at > created_at)
);
CREATE INDEX sessions_user ON sessions (user_id);
CREATE TABLE access_tokens (
    token_digest bytea PRIMARY KEY CHECK (octet_length(token_digest) = 32),
    session_id uuid NOT NULL REFERENCES sessions ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
CREATE INDEX access_tokens_by_session ON access_tokens (session_id);
CREATE INDEX expiring_access_tokens ON access_tokens (expires_at);
CREATE TABLE auth_throttles (
    subject_digest bytea PRIMARY KEY CHECK (octet_length(subject_digest) = 32),
    attempts integer NOT NULL CHECK (attempts >= 0),
    window_ends_at timestamptz NOT NULL
);
CREATE INDEX expiring_auth_throttles ON auth_throttles (window_ends_at);
CREATE TABLE refresh_tokens (
    token_digest bytea PRIMARY KEY CHECK (octet_length(token_digest) = 32),
    session_id uuid NOT NULL REFERENCES sessions ON DELETE CASCADE,
    parent_digest bytea,
    issued_at timestamptz NOT NULL DEFAULT now(),
    consumed_at timestamptz,
    UNIQUE (session_id, token_digest),
    UNIQUE (parent_digest),
    FOREIGN KEY (session_id, parent_digest) REFERENCES refresh_tokens (session_id, token_digest),
    CHECK (parent_digest IS DISTINCT FROM token_digest)
);
CREATE UNIQUE INDEX active_refresh_token ON refresh_tokens (session_id) WHERE consumed_at IS NULL;

CREATE TABLE nodes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 100),
    identity_fingerprint bytea NOT NULL UNIQUE CHECK (octet_length(identity_fingerprint) = 32),
    capacity_cpu_millis integer CHECK (capacity_cpu_millis > 0),
    capacity_memory_bytes bigint CHECK (capacity_memory_bytes > 0),
    capacity_disk_bytes bigint CHECK (capacity_disk_bytes > 0),
    capabilities jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(capabilities) = 'object'),
    last_seen_at timestamptz,
    draining boolean NOT NULL DEFAULT false,
    revoked_at timestamptz,
    CHECK (num_nonnulls(capacity_cpu_millis, capacity_memory_bytes, capacity_disk_bytes) IN (0, 3))
);

CREATE TABLE servers (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id uuid NOT NULL REFERENCES nodes,
    created_by uuid NOT NULL REFERENCES users,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    loader loader NOT NULL,
    minecraft_version text NOT NULL CHECK (length(minecraft_version) BETWEEN 1 AND 64),
    loader_version text,
    java_major smallint NOT NULL CHECK (java_major >= 8),
    jvm_preset text NOT NULL DEFAULT 'balanced' CHECK (jvm_preset IN ('balanced','aikar')),
    cpu_millis integer NOT NULL CHECK (cpu_millis > 0),
    memory_bytes bigint NOT NULL CHECK (memory_bytes > 0),
    heap_bytes bigint NOT NULL CHECK (heap_bytes > 0 AND heap_bytes < memory_bytes),
    disk_bytes bigint NOT NULL CHECK (disk_bytes > 0),
    eula_accepted_at timestamptz NOT NULL,
    eula_accepted_by uuid NOT NULL REFERENCES users,
    observed_state server_state NOT NULL DEFAULT 'provisioning',
    desired_running boolean NOT NULL DEFAULT false,
    restart_on_crash boolean NOT NULL DEFAULT true,
    update_on_restart boolean NOT NULL DEFAULT false,
    sleep_after_seconds integer CHECK (sleep_after_seconds >= 60),
    spec_revision bigint NOT NULL DEFAULT 1 CHECK (spec_revision > 0),
    content_revision bigint NOT NULL DEFAULT 0 CHECK (content_revision >= 0),
    control_epoch bigint NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    UNIQUE (id, node_id)
);
CREATE INDEX active_servers_on_node ON servers (node_id) WHERE deleted_at IS NULL;
CREATE TABLE port_allocations (
    node_id uuid NOT NULL REFERENCES nodes,
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    transport text NOT NULL CHECK (transport IN ('tcp','udp')),
    server_id uuid NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('game','query')),
    PRIMARY KEY (node_id, port, transport),
    UNIQUE (server_id, purpose, transport),
    FOREIGN KEY (server_id, node_id) REFERENCES servers (id, node_id)
);

CREATE TABLE server_memberships (
    server_id uuid NOT NULL REFERENCES servers,
    user_id uuid NOT NULL REFERENCES users,
    role text NOT NULL CHECK (role IN ('owner','operator','viewer','custom')),
    PRIMARY KEY (server_id, user_id)
);
CREATE TABLE permissions (
    code text PRIMARY KEY
);
CREATE TABLE stream_tickets (
    token_digest bytea PRIMARY KEY CHECK (octet_length(token_digest) = 32),
    session_id uuid NOT NULL REFERENCES sessions ON DELETE CASCADE,
    server_id uuid NOT NULL REFERENCES servers,
    channels text[] NOT NULL CHECK (
        cardinality(channels) BETWEEN 1 AND 5
        AND channels <@ ARRAY['console','telemetry','state','players','jobs']
        AND array_position(channels, NULL) IS NULL
    ),
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz
);
CREATE INDEX expiring_stream_tickets ON stream_tickets (expires_at);
INSERT INTO permissions VALUES
    ('server.read'), ('server.configure'), ('server.clone'), ('server.delete'),
    ('power.write'), ('power.kill'), ('console.read'), ('console.write'), ('telemetry.read'),
    ('files.read'), ('files.write'), ('sftp.manage'), ('content.read'), ('content.write'),
    ('updates.read'), ('updates.write'), ('backups.read'), ('backups.write'), ('backups.restore'),
    ('schedule.read'), ('schedule.write'), ('players.read'), ('players.moderate'), ('players.op'),
    ('members.manage'), ('audit.read'), ('webhooks.manage');
CREATE TABLE member_permissions (
    server_id uuid NOT NULL,
    user_id uuid NOT NULL,
    permission text NOT NULL REFERENCES permissions,
    PRIMARY KEY (server_id, user_id, permission),
    FOREIGN KEY (server_id, user_id) REFERENCES server_memberships ON DELETE CASCADE
);

CREATE TABLE secrets (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid REFERENCES servers,
    purpose text NOT NULL CHECK (purpose IN ('rcon','management','curseforge','discord','sftp','api','backup')),
    key_id text NOT NULL,
    wrapped_key bytea NOT NULL CHECK (octet_length(wrapped_key) > 0),
    nonce bytea NOT NULL CHECK (octet_length(nonce) = 12),
    ciphertext bytea NOT NULL CHECK (octet_length(ciphertext) >= 16),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (server_id, id, purpose),
    CHECK ((server_id IS NULL) = (purpose = 'curseforge'))
);
CREATE UNIQUE INDEX curseforge_secret ON secrets (purpose) WHERE server_id IS NULL;
CREATE UNIQUE INDEX server_management_secrets ON secrets (server_id, purpose)
    WHERE purpose IN ('rcon','management');
CREATE TABLE sftp_credentials (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL,
    user_id uuid NOT NULL,
    public_key text,
    password_hash text CHECK (password_hash LIKE '$argon2id$%'),
    writable boolean NOT NULL DEFAULT false,
    expires_at timestamptz,
    revoked_at timestamptz,
    CHECK (num_nonnulls(public_key, password_hash) = 1),
    FOREIGN KEY (server_id, user_id) REFERENCES server_memberships ON DELETE CASCADE
);
CREATE TABLE api_credentials (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users,
    token_digest bytea NOT NULL UNIQUE CHECK (octet_length(token_digest) = 32),
    scopes text[] NOT NULL CHECK (cardinality(scopes) > 0),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE TABLE artifacts (
    digest sha512 PRIMARY KEY,
    legacy_digest sha1 NOT NULL,
    bytes bigint NOT NULL CHECK (bytes >= 0),
    storage_key text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX artifacts_sha1 ON artifacts (legacy_digest);
CREATE TABLE uploads (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL REFERENCES servers,
    user_id uuid NOT NULL REFERENCES users,
    digest sha512 NOT NULL REFERENCES artifacts,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz
);
CREATE INDEX expiring_uploads ON uploads (expires_at);

CREATE TABLE artifact_releases (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    source artifact_source NOT NULL,
    project_ref text NOT NULL,
    version_ref text NOT NULL,
    file_ref text NOT NULL,
    version_label text NOT NULL,
    release_channel text NOT NULL CHECK (release_channel IN ('stable','beta','alpha','unknown')),
    kind artifact_kind NOT NULL,
    digest sha512 NOT NULL REFERENCES artifacts,
    supported_game_versions text[] NOT NULL DEFAULT '{}',
    supported_loaders loader[] NOT NULL DEFAULT '{}',
    server_side text NOT NULL CHECK (server_side IN ('required','optional','unsupported','unknown')),
    metadata jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(metadata) = 'object'),
    UNIQUE (source, project_ref, version_ref, file_ref),
    UNIQUE (id, digest),
    UNIQUE (id, kind)
);
CREATE TABLE release_dependencies (
    release_id uuid NOT NULL REFERENCES artifact_releases,
    source artifact_source NOT NULL,
    project_ref text NOT NULL,
    version_constraint text NOT NULL DEFAULT '',
    relationship text NOT NULL CHECK (relationship IN ('required','optional','incompatible','embedded')),
    PRIMARY KEY (release_id, source, project_ref, version_constraint, relationship)
);

CREATE TABLE pack_manifests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    release_id uuid NOT NULL UNIQUE,
    kind artifact_kind GENERATED ALWAYS AS ('modpack'::artifact_kind) STORED,
    format text NOT NULL CHECK (format IN ('mrpack','curseforge_server_zip','curseforge_manifest')),
    format_version text NOT NULL,
    raw_manifest jsonb NOT NULL CHECK (jsonb_typeof(raw_manifest) = 'object'),
    minecraft_version text NOT NULL,
    loader loader NOT NULL,
    loader_version text,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (release_id, kind) REFERENCES artifact_releases (id, kind)
);
CREATE TABLE pack_manifest_files (
    manifest_id uuid NOT NULL REFERENCES pack_manifests,
    path relative_path NOT NULL,
    entry_type text NOT NULL CHECK (entry_type IN ('download','override','server_override')),
    server_side text NOT NULL CHECK (server_side IN ('required','optional','unsupported')),
    release_id uuid,
    digest sha512 NOT NULL REFERENCES artifacts,
    PRIMARY KEY (manifest_id, path),
    UNIQUE (manifest_id, path, digest),
    FOREIGN KEY (release_id, digest) REFERENCES artifact_releases (id, digest)
);
CREATE TABLE server_packs (
    server_id uuid PRIMARY KEY REFERENCES servers,
    manifest_id uuid NOT NULL REFERENCES pack_manifests,
    policy update_policy NOT NULL DEFAULT 'notify_only',
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE tracked_files (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL REFERENCES servers,
    path relative_path NOT NULL,
    kind artifact_kind NOT NULL CHECK (kind <> 'modpack'),
    digest sha512 NOT NULL REFERENCES artifacts,
    release_id uuid,
    pack_manifest_id uuid,
    pack_path relative_path,
    ownership text NOT NULL CHECK (ownership IN ('manager','pack','user')),
    policy update_policy NOT NULL DEFAULT 'notify_only',
    discovered_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (server_id, path),
    FOREIGN KEY (release_id, digest) REFERENCES artifact_releases (id, digest),
    FOREIGN KEY (release_id, kind) REFERENCES artifact_releases (id, kind),
    FOREIGN KEY (pack_manifest_id, pack_path) REFERENCES pack_manifest_files MATCH FULL,
    FOREIGN KEY (pack_manifest_id, pack_path, digest) REFERENCES pack_manifest_files (manifest_id, path, digest),
    CHECK ((ownership = 'pack') = (pack_manifest_id IS NOT NULL)),
    CHECK (ownership <> 'pack' OR policy IN ('notify_only','pinned'))
);
CREATE UNIQUE INDEX tracked_core ON tracked_files (server_id) WHERE kind = 'core';
CREATE INDEX tracked_file_hash ON tracked_files (digest);

CREATE TABLE jobs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid REFERENCES servers,
    actor_id uuid REFERENCES users,
    kind text NOT NULL,
    state work_state NOT NULL DEFAULT 'queued',
    payload jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(payload) = 'object'),
    result jsonb CHECK (jsonb_typeof(result) = 'object'),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamptz NOT NULL DEFAULT now(),
    lease_owner uuid,
    lease_until timestamptz,
    fencing_epoch bigint CHECK (fencing_epoch > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    UNIQUE (server_id, id),
    CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
    CHECK ((state = 'running') = (lease_owner IS NOT NULL)),
    CHECK ((state IN ('succeeded','failed','cancelled')) = (finished_at IS NOT NULL))
);
CREATE INDEX ready_jobs ON jobs (available_at, id) WHERE state = 'queued';
CREATE INDEX expired_leases ON jobs (lease_until) WHERE state = 'running';
CREATE TABLE idempotency_keys (
    actor_id uuid NOT NULL REFERENCES users,
    scope text NOT NULL,
    key text NOT NULL CHECK (length(key) BETWEEN 1 AND 128),
    request_digest bytea NOT NULL CHECK (octet_length(request_digest) = 32),
    job_id uuid NOT NULL REFERENCES jobs,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (actor_id, scope, key)
);
CREATE TABLE schedules (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL REFERENCES servers,
    created_by uuid NOT NULL REFERENCES users,
    action text NOT NULL CHECK (action IN ('restart','backup','update_check','broadcast','command')),
    arguments jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(arguments) = 'object'),
    cron text,
    interval_seconds integer CHECK (interval_seconds >= 60),
    timezone text NOT NULL DEFAULT 'UTC',
    enabled boolean NOT NULL DEFAULT true,
    next_run_at timestamptz,
    deleted_at timestamptz,
    UNIQUE (server_id, id),
    CHECK (num_nonnulls(cron, interval_seconds) = 1),
    CHECK (enabled = (next_run_at IS NOT NULL)),
    CHECK (deleted_at IS NULL OR NOT enabled)
);
CREATE INDEX due_schedules ON schedules (next_run_at) WHERE enabled;
CREATE TABLE schedule_runs (
    server_id uuid NOT NULL,
    schedule_id uuid NOT NULL,
    scheduled_for timestamptz NOT NULL,
    job_id uuid NOT NULL UNIQUE,
    PRIMARY KEY (schedule_id, scheduled_for),
    FOREIGN KEY (server_id, schedule_id) REFERENCES schedules (server_id, id),
    FOREIGN KEY (server_id, job_id) REFERENCES jobs (server_id, id)
);

CREATE TABLE snapshots (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL REFERENCES servers,
    job_id uuid,
    kind text NOT NULL CHECK (kind IN ('manual','scheduled','pre_update','pre_restore')),
    state text NOT NULL CHECK (state IN ('creating','ready','failed','deleting','deleted')),
    content_revision bigint NOT NULL CHECK (content_revision >= 0),
    storage_key text UNIQUE,
    digest sha512,
    bytes bigint CHECK (bytes >= 0),
    inventory jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(inventory) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    retain_until timestamptz,
    UNIQUE (server_id, id),
    FOREIGN KEY (server_id, job_id) REFERENCES jobs (server_id, id),
    CHECK (state <> 'ready' OR num_nonnulls(storage_key, digest, bytes) = 3)
);
CREATE INDEX snapshots_server ON snapshots (server_id, created_at DESC);
CREATE TABLE backup_policies (
    server_id uuid PRIMARY KEY REFERENCES servers,
    keep_last integer NOT NULL DEFAULT 7 CHECK (keep_last > 0),
    retention_days integer NOT NULL DEFAULT 30 CHECK (retention_days > 0)
);

CREATE TABLE update_runs (
    job_id uuid PRIMARY KEY,
    server_id uuid NOT NULL,
    snapshot_id uuid,
    baseline_revision bigint NOT NULL CHECK (baseline_revision >= 0),
    trigger text NOT NULL CHECK (trigger IN ('manual','schedule','restart')),
    mode text NOT NULL CHECK (mode IN ('check','apply')),
    stage update_stage NOT NULL DEFAULT 'planned',
    plan_digest sha512 NOT NULL,
    previous_inventory jsonb NOT NULL CHECK (jsonb_typeof(previous_inventory) = 'object'),
    target_inventory jsonb NOT NULL CHECK (jsonb_typeof(target_inventory) = 'object'),
    failure_code text,
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (server_id, job_id) REFERENCES jobs (server_id, id),
    FOREIGN KEY (server_id, snapshot_id) REFERENCES snapshots (server_id, id),
    CHECK (snapshot_id IS NOT NULL OR stage NOT IN (
        'snapshotted','activated','checking','committed','rolling_back','rolled_back','restore_failed'
    ))
);
CREATE INDEX server_updates ON update_runs (server_id, updated_at DESC);
CREATE TABLE update_items (
    job_id uuid NOT NULL REFERENCES update_runs ON DELETE CASCADE,
    path relative_path NOT NULL,
    old_digest sha512 REFERENCES artifacts,
    new_digest sha512 REFERENCES artifacts,
    policy update_policy NOT NULL,
    decision text NOT NULL CHECK (decision IN ('install','replace','remove','notify','skip','conflict')),
    reason text NOT NULL,
    PRIMARY KEY (job_id, path),
    CHECK (decision IN ('notify','skip','conflict') OR old_digest IS DISTINCT FROM new_digest)
);

CREATE TABLE webhooks (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid NOT NULL,
    secret_id uuid NOT NULL,
    secret_purpose text GENERATED ALWAYS AS ('discord'::text) STORED,
    events text[] NOT NULL CHECK (cardinality(events) > 0),
    enabled boolean NOT NULL DEFAULT true,
    FOREIGN KEY (server_id, secret_id, secret_purpose) REFERENCES secrets (server_id, id, purpose)
);
CREATE TABLE outbox (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    server_id uuid REFERENCES servers,
    event_type text NOT NULL,
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE webhook_deliveries (
    webhook_id uuid NOT NULL REFERENCES webhooks,
    event_id uuid NOT NULL REFERENCES outbox,
    state work_state NOT NULL DEFAULT 'queued',
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_status integer CHECK (last_status BETWEEN 100 AND 599),
    PRIMARY KEY (webhook_id, event_id)
);
CREATE INDEX pending_deliveries ON webhook_deliveries (next_attempt_at) WHERE state = 'queued';

CREATE TABLE audit_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor_id uuid REFERENCES users,
    server_id uuid REFERENCES servers,
    request_id uuid,
    action text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('allowed','denied','succeeded','failed')),
    details jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object')
);
CREATE INDEX server_audit_events ON audit_events (server_id, id DESC);
CREATE FUNCTION reject_audit_rewrite() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit events are append-only' USING ERRCODE = '42501';
END;
$$;
CREATE TRIGGER audit_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION reject_audit_rewrite();

-- Grant this group to a separately provisioned, non-owner application login.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'clxtch_runtime') THEN
        CREATE ROLE clxtch_runtime NOLOGIN;
    END IF;
END;
$$;
REVOKE ALL ON SCHEMA clxtch FROM PUBLIC;
GRANT USAGE ON SCHEMA clxtch TO clxtch_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA clxtch TO clxtch_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA clxtch TO clxtch_runtime;
REVOKE INSERT, UPDATE, DELETE ON schema_migrations, permissions FROM clxtch_runtime;
REVOKE UPDATE, DELETE ON audit_events FROM clxtch_runtime;

INSERT INTO schema_migrations (version) VALUES (1);
COMMIT;
