<!-- Copyright (c) 2026 clxtch.dev -->
# Phase acceptance criteria

| Phase | Required evidence |
| --- | --- |
| 1. Architecture and repository | Readable boundary and recovery design, valid OpenAPI, typed browser stream frames, executable PostgreSQL schema, repeatable migration, audit immutability checks and a successful CI image build on Linux. |
| 2. Core and node runtime | Start, stop, restart, kill, create, clone and delete an isolated Minecraft instance from the normal API. Demonstrate resource limits under load, console reconnect, a consistent backup/restore, scheduler deduplication, node disconnect and stale-worker rejection. |
| 3. Content, recovery and authorization | Fixtures for all three providers and supported loader families, restricted downloads, dependency cycles and pinned conflicts. Demonstrate pack replacement preserving user data and a startup crash restoring the prior revision. Verify file/archive confinement, denied scoped access, audit tracking, protected admin operations and webhook retries. |
| 4. Dashboard and deployment | End-to-end browser flows for all permission domains, console, mod/plugin catalog, policy changes and update history. Verify fresh deployment, upgrade, rollback and host-loss restore on a supported Linux node. |

## Recovery cases to test during implementation

| Fault | Expected result |
| --- | --- |
| Two workers claim an interval or cron occurrence | A single schedule run and job survive. |
| A worker expires after the agent receives a mutation | The replacement worker reconciles the same job. A stale epoch cannot write. |
| Control plane crashes after content activation | The durable journal identifies the prior and candidate generations. The resumed job finishes health validation or restores the prior generation. |
| Required content is unavailable, ambiguous or conflicts with a pin | Planning identifies the exact issue and leaves the active generation untouched. |
| Pack removes files the operator edited | The files remain, with a recorded collision or ownership transition. |
| Startup probe or mod initialization fails | The original world and managed inventory are verified after rollback. |
| Rollback verification fails | Game traffic remains gated. Snapshot, job and recovery evidence stay available. |
| Disk fills while staging or restoring | The active generation stays intact and the job reports a quota or staging error. |
| Session or membership is revoked during a stream | The server closes or deauthorizes the stream and no longer accepts new jobs. |
| A scheduled job loses authorization | Dispatch fails with a recorded audit event. |
| The database is restored from older state | Reconcile the node journal and generation digests before granting mutation leases. |

Phase boundaries are approval points. Phase 1 changes the repository baseline. Implement the Phase 2 runtime after the repository owner confirms this phase.

Limit the Phase 2 integration environment to a trusted operator network. Exposing the control plane to users requires the session and per-route authorization gates, audit logging and security acceptance tests scheduled for Phase 3.
