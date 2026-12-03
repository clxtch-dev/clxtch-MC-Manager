<!-- Copyright (c) 2026 clxtch.dev -->
# Database design

PostgreSQL 17 is the source of truth for desired state, authorization, jobs and artifact inventory. The node journal is the source of truth for local effects awaiting acknowledgment. The [initial migration](../db/migrations/0001_initial.sql) is executable using psql with the bootstrap role.

| Domain | Tables and invariants |
| --- | --- |
| Access | `users`, `sessions`, `access_tokens`, `refresh_tokens`, `api_credentials`, `server_memberships`, `permissions`, `member_permissions`, `stream_tickets`. Case-insensitive email uniqueness, one usable refresh digest per family, same-family token ancestry and a server-scoped permission catalog. |
| Placement | `nodes`, `servers`, `port_allocations`. A port is unique by node and transport. Node admission uses row locks and reserves resources before queueing provisioning. |
| Secrets and transfer | `secrets`, `sftp_credentials`, `uploads`. Secrets carry key version, wrapped data key, AEAD nonce and ciphertext. SFTP passwords are verifiers. Upload tokens bind the actor and instance to an expiring digest. |
| Releases | `artifacts`, `artifact_releases`, `release_dependencies`. SHA-512 is the content-addressed key. SHA-1 is indexed for lookup. A provider project, version and file identify a release independently of binary identity. |
| Manifests | `pack_manifests`, `pack_manifest_files`, `server_packs`, `tracked_files`. An immutable normalized snapshot of the manifest accompanies the raw provider document. An installed file records digest, optional release, ownership and policy. Pack files point to the manifest entry that established the current baseline. |
| Work | `jobs`, `idempotency_keys`, `schedules`, `schedule_runs`, `update_runs`, `update_items`. An occurrence produces one durable job. Cross-table server IDs prevent jobs and snapshots from spanning instances accidentally. Update records capture baseline and target inventories and decisions, including skipped paths. |
| Recovery | `snapshots`, `backup_policies`. Ready snapshots require a verified object key, size and digest. Inventory records active pack, loader, core, tracked paths and policies at capture. |
| Evidence and delivery | `audit_events`, `outbox`, `webhooks`, `webhook_deliveries`. The runtime can append audit events. The owner-level trigger rejects row and table rewrites while enabled. Audit details include safe event IDs and provider status codes. |

## Concurrency and lifecycle

- An API transaction claims its idempotency key and inserts the matching job and accepted audit event. Use an insert with conflict detection or a transaction advisory lock over the actor and scope. The same key and digest reads back the original job. Commit before dispatch.
- Claim a job using `FOR UPDATE SKIP LOCKED`, set a finite lease and use database time for renewal. For mutating work, lock the server row, increment its control epoch and persist the new value on the job. Track lease owner and epoch in compare-and-swap writes. Run one exclusive typed operation per server, and reconcile the agent journal when a lease expires before dispatching another mutation. Use separate spec and content revisions to detect stale inputs.
- Use short transactions. Network calls, staging and health windows run outside database locks. Persist enough job state to restart deterministically. Insert outbox and audit rows in the transaction that commits the corresponding state. Keep ephemeral telemetry and console buffers bounded outside the database.
- Canonicalize and validate path and JSON values in Go before insertion. Store hashes as fixed-length byte arrays. HTTP uses lowercase hexadecimal hashes and decimal strings for byte counts, revisions and cursors. Serialize inventory JSON deterministically for plan hashing. Never store management secrets, signed download URLs or raw command data in audit details.
- Soft-delete users and servers to keep audit references stable. Remove ephemeral tokens and expired idempotency rows in bounded batches. Mark an object for GC only after checking all current releases, manifests, uploads, snapshots and pending jobs. Keep raw manifests and resolved pack inventory long enough to restore retained revisions. Respect explicit update snapshot pins before retention expiry.

## Bootstrap and upgrades

Run migrations with a separate administrative account able to create the application schema and group role. The `clxtch_runtime` role is a non-login privilege group. Create a dedicated login, provision its password through the deployment secret store, and grant group membership. Configure the application's search path to `clxtch,pg_catalog` or use qualified identifiers. Keep application and migrator credentials distinct. Avoid granting runtime connections schema ownership, role creation, or database superuser rights. The build tracks the maintained PostgreSQL 17 image series. Record the tested image digest for production releases and use that digest when deploying or restoring.

Migration 1 serializes on a database advisory key and records its version only after the DDL succeeds. Keep applied migrations immutable. Future migrations add versions, acquire the same key and update role grants as tables are added. Validate upgrades against a copy of production data, back up first, and use expand/contract steps for compatibility with rolling upgrades. If a migration cannot be reversed safely, restore the database and the corresponding node generations and object inventory together. Test that point-in-time recovery and digest validation work independently of the original worker.
