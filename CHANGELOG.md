<!-- Copyright (c) 2026 clxtch.dev -->
# Changelog

## 0.0.4

- Rebuilt the dashboard around a fleet inventory with server health counts, search, sorting, and one-click game address copying. The inventory loads every page of servers the account can access.
- Added shareable links to server pages, browser back and forward navigation, and a responsive layout for fleet, console, and worker management.
- Added filtered console log downloads and confirmation before restart or stop. Resource cards clear unavailable telemetry after a disconnect.
- Improved worker enrollment and capacity views, including storage capacity, pagination, and explicit placement status.
- Added a repeatable Windows test bundle build that packages the dashboard, panel, launcher, admin reset tool, and Linux worker.

## 0.0.3

- Creating an instance can now queue its first start automatically after successful provisioning. The dashboard enables this by default.
- An empty installation can configure, provision and start a default Vanilla instance when a trusted Docker worker connects and EULA acceptance is explicit.
- Added a Linux worker installer that configures the agent, generates mutual TLS identities and prepares the connection files for the Windows launcher.

## 0.0.2

- Added per-server Activity with paginated operation history, job details, and cancellation for eligible queued jobs.
- Added dashboard controls for SFTP credentials, Discord webhooks, and the server list message and icon.
- Added local JAR and ZIP uploads, installed-file detection and removal, pack update policies, and per-file update decisions to the Content tab.
- Made paginated dashboard views cancel superseded requests, so changes to a directory or catalog query cannot be overwritten by stale responses.
- Documented browser and API access to the new operations. The default GitHub workflows check the source and run the Docker/XFS smoke test without publishing a release.
