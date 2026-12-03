<!-- Copyright (c) 2026 clxtch.dev -->
# Changelog

## 0.0.2

- Added per-server Activity with paginated operation history, job details, and cancellation for eligible queued jobs.
- Added dashboard controls for SFTP credentials, Discord webhooks, and the server list message and icon.
- Added local JAR and ZIP uploads, installed-file detection and removal, pack update policies, and per-file update decisions to the Content tab.
- Made paginated dashboard views cancel superseded requests, so changes to a directory or catalog query cannot be overwritten by stale responses.
- Documented browser and API access to the new operations. The default GitHub workflows check the source and run the Docker/XFS smoke test without publishing a release.
