-- Copyright (c) 2026 clxtch.dev
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL search_path = clxtch, pg_catalog;

DO $$
DECLARE
    actor uuid;
    host_node uuid;
    main_server uuid;
    other_server uuid;
    snapshot uuid;
    update_job uuid;
    session uuid;
    manifest uuid;
    pack_release uuid;
    artifact sha512 := decode(repeat('aa', 64), 'hex');
    second_artifact sha512 := decode(repeat('bb', 64), 'hex');
BEGIN
    IF (SELECT count(*) FROM schema_migrations WHERE version = 1) <> 1 THEN
        RAISE EXCEPTION 'missing migration record';
    END IF;

    INSERT INTO users (email, password_hash)
    VALUES ('contract-fixture@example.invalid', '$argon2id$integration-fixture')
    RETURNING id INTO actor;
    INSERT INTO sessions (user_id, expires_at)
    VALUES (actor, now() + interval '1 day') RETURNING id INTO session;
    INSERT INTO refresh_tokens (token_digest, session_id)
    VALUES (decode(repeat('ab',32),'hex'), session);

    BEGIN
        INSERT INTO refresh_tokens (token_digest, session_id)
        VALUES (decode(repeat('ac',32),'hex'), session);
        RAISE EXCEPTION 'accepted multiple live refresh tokens';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
    UPDATE refresh_tokens SET consumed_at = now() WHERE session_id = session;
    INSERT INTO refresh_tokens (token_digest, session_id, parent_digest)
    VALUES (decode(repeat('ac',32),'hex'), session, decode(repeat('ab',32),'hex'));

    INSERT INTO nodes (name, identity_fingerprint, capacity_cpu_millis, capacity_memory_bytes, capacity_disk_bytes)
    VALUES ('fixture-node', decode(repeat('ab',32),'hex'), 16000, 17179869184, 68719476736)
    RETURNING id INTO host_node;

    INSERT INTO servers (node_id, created_by, name, loader, minecraft_version, java_major, cpu_millis,
        memory_bytes, heap_bytes, disk_bytes, eula_accepted_at, eula_accepted_by)
    VALUES (host_node, actor, 'fixture-main', 'paper', '1.21.9', 21, 2000, 4294967296, 3221225472,
        8589934592, now(), actor) RETURNING id INTO main_server;
    INSERT INTO servers (node_id, created_by, name, loader, minecraft_version, java_major, cpu_millis,
        memory_bytes, heap_bytes, disk_bytes, eula_accepted_at, eula_accepted_by)
    VALUES (host_node, actor, 'fixture-other', 'paper', '1.21.9', 21, 2000, 4294967296, 3221225472,
        8589934592, now(), actor) RETURNING id INTO other_server;

    INSERT INTO port_allocations VALUES (host_node, 25565, 'tcp', main_server, 'game');
    BEGIN
        INSERT INTO port_allocations VALUES (host_node, 25565, 'tcp', other_server, 'game');
        RAISE EXCEPTION 'accepted duplicate TCP port';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;

    INSERT INTO artifacts (digest, legacy_digest, bytes, storage_key) VALUES
        (artifact, decode(repeat('ac',20),'hex'), 128, 'fixture/a'),
        (second_artifact, decode(repeat('bc',20),'hex'), 256, 'fixture/b');

    BEGIN
        INSERT INTO artifacts (digest, legacy_digest, bytes, storage_key)
        VALUES (decode('00','hex'), decode(repeat('ac',20),'hex'), 1, 'fixture/invalid');
        RAISE EXCEPTION 'accepted invalid SHA-512 length';
    EXCEPTION WHEN check_violation THEN NULL;
    END;

    INSERT INTO artifact_releases (source, project_ref, version_ref, file_ref, version_label,
        release_channel, kind, digest, server_side)
    VALUES ('modrinth','fixture','v1','file','1.0.0','stable','modpack',artifact,'required')
    RETURNING id INTO pack_release;
    INSERT INTO pack_manifests (release_id, format, format_version, raw_manifest, minecraft_version, loader)
    VALUES (pack_release,'mrpack','1','{}','1.21.9','paper') RETURNING id INTO manifest;
    INSERT INTO pack_manifest_files (manifest_id, path, entry_type, server_side, digest)
    VALUES (manifest,'plugins/fixture.jar','download','required',artifact);
    INSERT INTO server_packs (server_id, manifest_id) VALUES (main_server, manifest);
    INSERT INTO tracked_files (server_id, path, kind, digest, ownership, pack_manifest_id, pack_path, policy)
    VALUES (main_server,'plugins/fixture.jar','plugin',artifact,'pack',manifest,'plugins/fixture.jar','pinned');

    BEGIN
        UPDATE tracked_files SET digest = second_artifact WHERE server_id = main_server;
        RAISE EXCEPTION 'accepted tracked file with a different digest from manifest entry';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO tracked_files (server_id, path, kind, digest, ownership)
        VALUES (main_server,'plugins/../fixture.jar','plugin',artifact,'user');
        RAISE EXCEPTION 'accepted traversal path';
    EXCEPTION WHEN check_violation THEN NULL;
    END;

    INSERT INTO jobs (server_id, kind) VALUES (main_server,'update') RETURNING id INTO update_job;
    INSERT INTO snapshots (server_id, kind, state, content_revision, storage_key, digest, bytes)
    VALUES (other_server,'manual','ready',0,'fixture/snapshot',artifact,128) RETURNING id INTO snapshot;
    INSERT INTO update_runs (job_id, server_id, baseline_revision, trigger, mode, plan_digest,
        previous_inventory, target_inventory)
    VALUES (update_job,main_server,0,'manual','apply',artifact,'{}','{}');

    BEGIN
        UPDATE update_runs SET snapshot_id = snapshot WHERE job_id = update_job;
        RAISE EXCEPTION 'accepted another server''s snapshot';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        UPDATE update_runs SET stage = 'activated' WHERE job_id = update_job;
        RAISE EXCEPTION 'allowed activation without a snapshot';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END;
$$;

SET LOCAL ROLE clxtch_runtime;
INSERT INTO audit_events (action, outcome) VALUES ('fixture.verify', 'succeeded');
DO $$
BEGIN
    BEGIN
        UPDATE audit_events SET action = 'rewritten';
        RAISE EXCEPTION 'runtime role rewrote audit history';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
    IF has_table_privilege(current_user, 'clxtch.audit_events', 'DELETE,TRUNCATE') THEN
        RAISE EXCEPTION 'runtime role can delete audit history';
    END IF;
END;
$$;
RESET ROLE;
DO $$
BEGIN
    BEGIN
        TRUNCATE audit_events;
        RAISE EXCEPTION 'owner trigger allowed audit truncation';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END;
$$;
ROLLBACK;
