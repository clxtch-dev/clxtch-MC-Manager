<!-- Copyright (c) 2026 clxtch.dev -->
# clxtch MC-Manager

Version **0.0.4**

A self-hosted control plane for Minecraft Java Edition servers, by [clxtch.dev](https://clxtch.dev). The repository targets [clxtch-dev/clxtch-MC-Manager](https://github.com/clxtch-dev/clxtch-MC-Manager.git).

The repository contains the Go control plane and Linux node agent, the React dashboard, the PostgreSQL database, and the API contracts.

- [Deploy the panel and enroll a worker](docs/deploy.md)
- [Deploy on Windows Server with Hyper-V and Docker](docs/windows-server.md)
- [Implementation coverage and verification limits](docs/implementation.md)
- [Version history](CHANGELOG.md)

## Run the Windows test build

Extract the Windows x64 test ZIP and run `Start-MC-Manager.cmd` from the extracted folder. The launcher starts PostgreSQL and opens the dashboard at [http://localhost:58443](http://localhost:58443). The first launch downloads PostgreSQL and prints the password for `admin@localhost.test` in the launcher window. Existing local installations keep their account and data.

To build the ZIP from a checkout, have Go and Node.js on PATH and run the following in PowerShell.

```powershell
.\deploy\windows\Build-TestBundle.ps1
```

The ZIP lands in `bin`. The included Linux worker can run Minecraft with Docker using the [Windows Server deployment guide](docs/windows-server.md).

## Start the Phase 1 database

Install Docker Engine with the Compose plugin, or Docker Desktop in Linux container mode. Copy `.env.example` to `.env` and set `POSTGRES_PASSWORD` to a strong random value. Use Compose single quotes around a value containing dollar signs. The file is ignored by Git.

```sh
docker compose config --quiet
docker compose build
docker compose up -d --wait postgres
docker compose run --rm migrate
docker compose exec -T postgres psql -U clxtch_admin -d clxtch -c "TABLE clxtch.schema_migrations"
```

Use your configured database and role names in the last command if you changed the defaults. Migration 1 takes an advisory lock and commits its schema and version row in one transaction. Rerunning it leaves the existing schema and data intact. PostgreSQL uses a named volume and has no published ports. `docker compose down` stops the stack and preserves the volume. The Compose login is a bootstrap administrator. Provision a dedicated login granted `clxtch_runtime` when deploying the application, and keep bootstrap credentials out of application containers. Production backup and upgrade procedures are in the [database design](docs/database.md).

## Repository layout

```text
.github/workflows/       CI for contracts, database integration and image build
contracts/               OpenAPI 3.1 and WebSocket frame schemas
db/                      PostgreSQL image and transactional migrations
docs/                    Architecture, database, API, node and acceptance design
tests/                   Contract tests and PostgreSQL integration checks
cmd/                     Control-plane and Linux worker executables
internal/                Runtime, catalog, API and PostgreSQL packages
web/                     React and TypeScript dashboard
deploy/                  Container configuration and systemd examples
```

- [Architecture and operational design](docs/architecture.md)
- [Database and migration conventions](docs/database.md)
- [HTTP and WebSocket semantics](docs/api.md)
- [Node agent and runtime protocol](docs/node-agent.md)
- [Phase acceptance criteria](docs/acceptance.md)

## Validate Phase 1

The CI workflow uses Python 3.13 for linting, static type checking and contract tests. PostgreSQL integration checks run against the image built from this checkout.

```sh
python -m pip install -r tests/requirements.txt
python -m ruff check tests
python -m mypy --strict tests
python -m unittest discover -s tests -p "test_*.py"
docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U clxtch_admin -d clxtch -f - < tests/database.sql
```

The last command uses a POSIX shell. In PowerShell, pipe `Get-Content -Raw tests/database.sql` into the same `docker compose exec` command. The integration fixture rolls back its data changes.

## Initialize a local Git checkout

With Git installed, initialize the checkout if needed and use the target repository as the remote. Confirm repository access and license terms before publication.

```sh
git init -b main
git remote add origin https://github.com/clxtch-dev/clxtch-MC-Manager.git
git add .
git commit -m "Define Phase 1 architecture and bootstrap database"
```

Copyright (c) 2026 clxtch.dev. See [LICENSE](LICENSE) for the owner’s license template.
