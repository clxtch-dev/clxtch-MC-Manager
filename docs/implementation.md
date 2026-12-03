<!-- Copyright (c) 2026 clxtch.dev -->
# Implementation coverage

The control plane uses pinned mutual TLS over HTTPS to reach workers. The database owns jobs, revision metadata and permissions. Each Linux worker owns Docker and its XFS instance directories. The dashboard ships as static assets in the control-plane image.

| Area | Current implementation |
| --- | --- |
| Instance runtime | Provisioning, lifecycle controls, stopped same-node clones, per-instance Docker limits and XFS project quotas. Loader adapters cover Vanilla, Paper, Purpur, Fabric, Forge, NeoForge, Velocity and BungeeCord, subject to the Java and upstream artifact availability for each version. |
| Console and observation | Browser WebSockets with bounded replay, Docker log tailing, private RCON, private Minecraft management protocol player queries and Docker stdin for proxies. Tick metrics are available from Paper and Purpur. |
| Content | Modrinth, Hangar and CurseForge catalog adapters. Catalog, verified URL and staged JAR/ZIP imports. Compatible standalone releases, Modrinth pack manifests, published CurseForge server ZIPs, and hash-based Modrinth identification of manually copied JARs. |
| Updates | Durable per-item and pack policies, scheduling, restart-triggered checks, pre-update snapshots, atomic Linux directory exchange, private startup validation and rollback. An unknown version series or ambiguous dependency is surfaced for operator review. |
| Files and backups | Browser file operations, a text editor with JSON validation, ZIP and tar.gz handling, expiring SFTP credentials, local snapshots with digest validation, restore and retention. |
| Administration | Argon2id, scoped tokens, rotating sessions, per-server roles, audit records, provider key encryption and Discord delivery with retries. |
| Players | Online players and roster endpoints, moderation, crash restart and an optional sleep/wake gateway for game servers. |

## Operating limits

- Deployment tests on a Linux Docker and XFS worker are required to validate real JVM launches, loader compatibility, quota enforcement and update recovery. The PostgreSQL integration test uses a simulated TLS agent.
- The dashboard exposes the common operating flows. Some controls, including staged artifact uploads, SFTP credential management, presentation, pack policy and Discord setup, are available through the API.
- Backup objects and upload staging use local filesystems. Cross-node clone, off-host object storage, immutable external audit retention, and a persistent end-to-end agent event stream remain follow-up work.
- Pack installs preserve protected world and server files. CurseForge packs require a distributable published server ZIP. A Modrinth pack requires the instance's exact loader and game version. The agent refuses arbitrary install scripts.
- Node-local Minecraft properties contain the private control credentials the JVM consumes. Restrict worker filesystem and backup access, and keep RCON and the management port unpublished.
