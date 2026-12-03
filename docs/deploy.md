<!-- Copyright (c) 2026 clxtch.dev -->
# Run clxtch MC-Manager

On Windows Server, follow the [Hyper-V and native Windows service setup](windows-server.md).

The panel runs as an unprivileged container with a React frontend and the Go control plane. The agent runs as a privileged Linux host service so it can use local Docker and XFS project quotas. Keep the Docker socket on the worker. The runnable implementation uses a pinned mutual-TLS HTTPS agent protocol. The gRPC stream in the original [design](node-agent.md) remains a protocol target.

## Requirements

- Docker Engine and Compose on the control-plane host.
- A Linux worker with Docker Engine, cgroup v2 memory and CPU controllers, XFS with project quota enforcement, and the `xfs_quota` binary. Docker Desktop is suitable for the panel database and frontend. The game runner needs the Linux worker and XFS quota configuration.
- A TLS certificate for the panel hostname and a separate private CA for agent transport. Issue a certificate with Server Authentication and the configured agent hostname in its SAN. Issue a different client certificate with Client Authentication for the panel. Restrict the agent listener to the panel's private network.
- Separate instance and backup directories. Provision independent filesystem capacity for retained backups and upload staging. Full-tree content activation can require room for two complete generations inside the instance's quota.

## Bring up PostgreSQL and the panel

1. Copy `.env.example` to `.env`, choose a random `POSTGRES_PASSWORD`, and start the database.

   ```sh
   docker compose build
   docker compose up -d --wait postgres
   docker compose run --rm migrate
   ```

2. Create the application login inside PostgreSQL.

   ```sh
   docker compose exec postgres psql -U clxtch_admin -d clxtch
   ```

   ```sql
   CREATE ROLE clxtch_app LOGIN;
   GRANT clxtch_runtime TO clxtch_app;
   \password clxtch_app
   \q
   ```

3. Create a private ignored `secrets/` directory. The API container uses UID 10001. Grant it read access to the files while keeping them private to the service. Configure the following files and keep recoverable copies of encryption keys and certificates.

   | Filename | Contents |
   | --- | --- |
   | `db-url` | PostgreSQL DSN for `clxtch_app` at hostname `postgres`. URI-encode password symbols. The default Compose database network is isolated. Require certificate-validated PostgreSQL TLS for remote database deployments. |
   | `session-key` | Random 32-byte value encoded as standard Base64. |
   | `secret-key` | A different random 32-byte Base64 value for provider and webhook encryption. Changing it without rewrapping makes existing records unreadable. |
   | `https.pem`, `https.key` | Panel TLS certificate chain and private key. |
   | `agent-ca.pem` | Agent transport CA certificate. |
   | `control.pem`, `control.key` | Panel's agent client certificate and key. |

   `openssl rand -base64 32` can generate each independent key.

4. Set `CLXTCH_ORIGIN` in `.env` to the exact HTTPS browser origin, including the port when required. Set `CLXTCH_GAME_HOST` to the advertised game address. Keep `CLXTCH_PANEL_BIND=127.0.0.1` for same-host access or use a properly configured TLS edge. `CLXTCH_NODES` is a JSON object mapping node UUIDs to private HTTPS addresses. A colocated worker can use the Docker host bridge address with a matching TLS SAN. Its listener must accept the bridge connection. Add one new unregistered node per enrollment. Restart the API after editing its environment.

5. Build the API image and create the first administrator with the bootstrap command. Pass the password on standard input from a secure prompt or secret manager.

   ```sh
   docker compose -f docker-compose.yml -f deploy/compose.runtime.yml build api
   docker compose -f docker-compose.yml -f deploy/compose.runtime.yml run --rm -T api admin bootstrap admin@example.com
   docker compose -f docker-compose.yml -f deploy/compose.runtime.yml up -d api
   ```

   Open the configured HTTPS origin. Session cookies are Secure and the API checks Origin and CSRF on browser mutations.

## Enroll a worker

1. Build the agent on Linux with `go build -o clxtch-agent ./cmd/clxtch-agent`. Install it under `/usr/local/bin`. Mount the instance filesystem with XFS project quota accounting and enforcement. Verify the agent's data path lies on that mount. The host firewall should allow the configured game port range, currently TCP 25565–25664, and restrict the agent endpoint to the control plane. RCON port 25575 stays on the instance bridge.
2. Pull suitable Java runtime images with Docker and place their immutable registry digests in the JSON map `CLXTCH_JAVA_IMAGES`, keyed by major version. For example, map `"21"` to your chosen `eclipse-temurin@sha256:…` digest. Java requirements come from the Minecraft version metadata.
3. Copy [agent.env.example](../deploy/agent.env.example) to `/etc/clxtch/agent.env`. Assign a UUID matching one entry in `CLXTCH_NODES`. Set conservative node capacity. Set `CLXTCH_CONTROL_CERT_SHA256` to the lowercase SHA-256 fingerprint of the panel's client certificate. A fingerprint can be extracted with `openssl x509 -in control.pem -outform DER | openssl dgst -sha256`. Keep the agent private key readable only by the agent service.
4. Install the example [systemd service](../deploy/clxtch-agent.service), adjust its writable paths if needed, and start it. In the panel's Nodes page, enroll the node using the fingerprint of `agent.pem`. The panel checks the fingerprint before sending any HTTP operation. Capacity appears after a successful heartbeat. Create an instance, select a loader and Minecraft version, review the Minecraft EULA, and start the provisioned instance.

## Build and run without the panel container

```sh
cd web
npm ci
npm run build
cd ..
go build ./cmd/...
go test ./...
```

Use Go 1.26 and Node.js 24. For the API, set `CLXTCH_DATABASE_URL`, `CLXTCH_SESSION_KEY`, `CLXTCH_HTTPS_CERT`, `CLXTCH_HTTPS_KEY`, and `CLXTCH_ORIGIN`. Alternatively set `CLXTCH_BEHIND_TLS_PROXY=true` and restrict the plain listener to a trusted local proxy. Set `CLXTCH_WEB_DIR` to the built dashboard if running outside the repository. Set the agent client certificate variables, nodes, secret key and upload directory as described above. For isolated development, omit nodes to use the authenticated interface without a game engine.

## Verify and operate

The database tests and control-plane integration test use a disposable migrated PostgreSQL database. To run Go integration locally, set `CLXTCH_TEST_DATABASE_URL` to such a database and run `go test -count=1 ./...`. The integration test creates fixture rows and uses a simulated TLS agent. Run it only against a fresh disposable database. On a Linux worker, validate world startup, graceful saving, storage quota enforcement, supported Java versions, content activation and rollback with a test instance before hosting player data.

Back up PostgreSQL, the agent backup root, node credentials, private keys and uploader storage. Periodically test reading back an archive and restoring into a spare instance. On the current implementation, clone works between stopped instances on the same node. A worker move requires a verified off-host copy and operator-managed metadata.

See the [implementation coverage](implementation.md) for supported runtime paths and remaining work.
