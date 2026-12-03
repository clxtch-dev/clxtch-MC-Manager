<!-- Copyright (c) 2026 clxtch.dev -->
# Node agent and runtime protocol

The node agent opens an outbound mTLS gRPC connection to the control plane. An administrator enrolls a certificate SHA-256 fingerprint before first connection. Match the fingerprint and trusted issuer on each new connection, scope RPC messages to that identity, and reject a revoked node. Trust configured CAs only. Rotate certificates by authorizing the replacement through an administrator-controlled handover. Each node reports its capacity and capabilities after connecting, and sends a heartbeat every 10 seconds. Mark it unavailable after 30 seconds without heartbeat. Keep new registrations ineligible for placement until the first verified capacity report.

Both `clxtch-api` and `clxtch-agent` identify themselves as clxtch MC-Manager by clxtch.dev in their CLI help and version output. Emit executable role, build version and revision as structured startup fields.

The control-plane binary exposes a local `admin bootstrap` command for first access. Read the secret from a protected terminal prompt or standard input, hash it before storage, and serialize creation using a transaction advisory lock. Write the administrator and bootstrap audit event together. Refuse subsequent bootstrap if an administrator already exists. Public account creation is disabled.

## Control channel

Use versioned protobuf messages in the Phase 2 Go module. A node starts a bidirectional `Agent.Connect` stream with `Hello` containing supported protocol versions, node ID, capabilities, agent boot ID and last known operation summaries. The control plane replies with the negotiated protocol version and limits. Incompatible versions fail closed. TLS provides transport authentication and gRPC keepalive complements application heartbeats.

| Direction | Message | Required data |
| --- | --- | --- |
| API to agent | Execute | Job UUID, server UUID, node UUID, mutation epoch, expected spec and content revisions, expiry, typed action body and request hash |
| API to agent | Cancel | Job UUID and epoch. Before irreversible effects, cancel at a documented checkpoint. After activation, request completion or rollback. |
| API to agent | Query | Server UUID and optional job UUID for read-only reconciliation |
| Agent to API | Accepted or rejected | Job UUID, epoch and stable failure code when rejected |
| Agent to API | Progress or terminal result | Job UUID, epoch, durable checkpoint, generation identifiers and evidence digests where applicable |
| Agent to API | Heartbeat or observation | Boot ID, capacity, reservations, capability flags, instance states, timestamps and bounded telemetry |
| API to agent | Commit acknowledgment | Job UUID, epoch and committed content revision |
| API to agent | Tail | Server UUID and optional console cursor. Use a separately flow-controlled channel for console and telemetry. |

Actions are discriminated operations for provision, clone, power, console, file, backup, restore and update. Transfer files and snapshots via bounded TLS streams or short-lived object grants bound to exact keys and operations. Control messages carry references and expected digests. They have a 1 MiB default limit. Never pass host paths, shell commands, container flags or external credentials as untyped agent parameters. Use at most one active control stream per node and fence replaced sessions.

The agent validates ownership, revisions, deadline and a monotonically increasing per-server epoch against a fsynced journal. Repeating the same job ID, epoch and request hash returns the recorded checkpoint. Reject the same identity with a different hash or a lower epoch. A higher epoch may adopt the same unfinished operation after reconciliation and must clear or quarantine an old job before replacing it. Record intent before side effects and report an effect only after it is observable. Treat expired dispatch differently from an already-started recovery operation. During downtime, suspend external control while allowing existing game workloads to continue. On restart, inspect only containers carrying the node and server ownership labels and compare their generation and spec to the journal.

## Engine and Minecraft adapters

Use an allowlisted image digest and launcher recipe, plus instance-specific data, configuration and private network. Never expose RCON or the built-in Minecraft management port outside the instance network. Enforce an explicit cross-instance traffic policy. Preflight validates CPU and memory controllers and a write test verifies project-quota enforcement on an allocated test path. Fail admission if enforcement cannot be established. Build a separate quota for staging and reject work if active and rollback storage cannot coexist within the node's safe reserve.

- Mojang's server management protocol uses JSON-RPC over WebSocket with bearer authentication. Probe `rpc.discover` and negotiate only supported methods for players, server settings, save, stop and state notifications. The agent uses the private endpoint and the current protocol capability map. The browser never receives the management token. [Mojang management protocol introduction](https://www.minecraft.net/en-us/article/minecraft-java-edition-1-21-9) · [Mojang later protocol changes](https://www.minecraft.net/en-us/article/minecraft-java-edition-26-3)
- Use RCON with a unique password, allowed only from the node's transport adapter on the private network. Use Docker attach or a managed process stdin where the launcher preserves stdin. Arbitrary command execution may require these transports even when the management API supplies typed methods. Select a transport before dispatch. If transmission might have succeeded, surface uncertainty instead of replaying a command over a fallback.
- Collect monotonic resource deltas, memory and quota usage from Docker/cgroups and the quota subsystem. Use authenticated adapter signals for exact player and tick metrics. Log-derived readiness requires a versioned adapter and a positive protocol probe. A successful TCP connection or early management socket alone does not prove world readiness.
- Scope SFTP keys and generated credentials by user, instance and expiry. Present a pinned node host key. Resolve paths through the same confinement layer as HTTP writes, map permission changes to a safe mode mask, and terminate or drain writable handles before snapshot or generation switch. Revalidate membership and revocations when reconnecting and periodically during active sessions.
