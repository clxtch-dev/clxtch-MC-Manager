<!-- Copyright (c) 2026 clxtch.dev -->
# Windows Server deployment

For a local panel test, extract the Windows preview and double-click
`Start-MC-Manager.cmd`. It downloads and checks the portable PostgreSQL
archive on first launch, creates a private loopback database, opens the
panel in your browser and prints the generated admin password once. The
launcher keeps its state in `%LOCALAPPDATA%\clxtch\MC-Manager\local-preview`.
It serves HTTP on the loopback interface at `http://localhost:58443`.
Press Enter in the launcher window to stop the panel and
database. Without a starter worker configuration, the launcher starts only the panel and database.

## Start the first Minecraft server automatically

The 0.0.3 test bundle includes a Linux amd64 agent and `deploy/Install-Worker.sh`. On a Linux Docker host or Linux Hyper-V guest with an XFS project quota mount, extract the complete bundle and run:

```bash
sudo bash deploy/Install-Worker.sh worker.example.com 192.168.1.20 /mnt/minecraft/instances /srv/clxtch/backups /tmp/clxtch-panel-export
```

Use the worker's reachable DNS name or IPv4 address and its private bind address. The destination must be new. The installer pulls Java 21, installs the agent service and exports four connection files. Transfer those files securely, including the controller's client key, next to `Start-MC-Manager.cmd` on Windows. Review the [Minecraft EULA](https://www.minecraft.net/en-us/eula), then set `acceptEULA` to `true` in `starter-worker.json` if you accept it.

Double-click the launcher. It starts the local database and panel and waits for a verified worker heartbeat before provisioning and starting the default Vanilla instance. Allow time for the first image and Minecraft downloads and for world generation. Follow provisioning and power operations under Activity. The automatic setup runs on an empty database and does not recreate a deleted starter instance.

On an existing database with servers, open **New server** and keep **Start when installation finishes** selected to provision and start another instance in one request.

Run the whole stack in a Linux Hyper-V guest on the Windows Server host, or run the panel as a native Windows service and put the Docker worker in the guest. Both layouts keep Linux cgroup and XFS quota enforcement. Docker Desktop does not support Windows Server. A Windows-container engine cannot run these Linux images. [Docker support](https://docs.docker.com/desktop/troubleshoot-and-support/faqs/windowsfaqs/) · [Supported Hyper-V Linux guests](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/supported-linux-and-freebsd-virtual-machines-for-hyper-v-on-windows)

## Hyper-V worker

1. Enable the Hyper-V role and configure a virtual switch. Select a switch with the connectivity the guest needs for package downloads, Minecraft clients and the panel. If Windows itself is virtualized, verify that the outer host supports and exposes nested virtualization.
2. Prepare a generation-2 Linux system VHDX and a dedicated data VHDX. Attach existing disks with [New-WorkerVM.ps1](../deploy/windows/New-WorkerVM.ps1), running PowerShell as administrator. This script neither formats disks nor starts the guest.

   ```powershell
   .\deploy\windows\New-WorkerVM.ps1 -SwitchName 'Server LAN' -SystemVhdx 'D:\VMs\linux.vhdx' -DataVhdx 'D:\VMs\minecraft-data.vhdx'
   Start-VM -Name clxtch-worker
   ```

3. In the guest, install Docker Engine and the Compose plugin using the distribution's [Docker instructions](https://docs.docker.com/engine/install/). Install `xfsprogs`, mount the dedicated instance filesystem with `prjquota`, and verify `xfs_quota -x -c 'state -p' <mount-point>` reports accounting and enforcement enabled. Configure a separate backup directory. Use the [worker enrollment instructions](deploy.md#enroll-a-worker) to install the agent and configure pinned mutual TLS.
4. For the all-Docker layout, run the [Compose setup](deploy.md#bring-up-postgresql-and-the-panel) **inside the guest**. Set the browser origin to the guest's HTTPS address and the game hostname to the guest address reachable by players. A colocated API container can use `host.docker.internal` for the agent if the listener is reachable from Docker's bridge and the certificate includes that name. Limit access to the agent port to the panel. The game ports are TCP 25565–25664. If using SFTP, route the configured SFTP port too.

## Native Windows panel service

1. Keep the built `web/dist` next to the API executable. Use PostgreSQL 17 on Windows or a separate host and apply [the migration](../db/migrations/0001_initial.sql) as an administrator. Create the application login with the `clxtch_runtime` grant. Keep the DSN, two independent 32-byte Base64 keys and TLS private key in service-readable files. Initialize the admin once in a regular PowerShell session with `CLXTCH_DATABASE_URL_FILE` set. Pass the password through standard input to `clxtch-mc-manager.exe admin bootstrap EMAIL`.
2. Copy [panel-service.example.json](../deploy/windows/panel-service.example.json) to an installation configuration outside the checkout. Use absolute paths and set `CLXTCH_NODES` to a serialized JSON object mapping the guest node UUID to its pinned HTTPS endpoint. Add `CLXTCH_AGENT_CA`, `CLXTCH_AGENT_CLIENT_CERT` and `CLXTCH_AGENT_CLIENT_KEY` as absolute paths for enrollment. Set `CLXTCH_GAME_HOST` to the Linux guest's game hostname.
3. Provision a dedicated, least-privileged Windows account with **Log on as a service**. Give the account read access to the installed executable, dashboard and secrets, plus write access to the configured log and upload directories. Create the log directory before starting the service. Keep the example loopback listener for local access or configure a dedicated HTTPS listener and the corresponding host firewall rule.
4. Run [Register-PanelService.ps1](../deploy/windows/Register-PanelService.ps1) in elevated PowerShell. Pass the executable, configuration and a credential for the service account.

   ```powershell
   $account = Get-Credential
   .\deploy\windows\Register-PanelService.ps1 -Executable 'C:\Program Files\clxtch\clxtch-mc-manager.exe' -Configuration 'C:\ProgramData\clxtch\panel-service.json' -Account $account
   Start-Service ClxtchMCManager
   Get-Service ClxtchMCManager
   ```

   Confirm `/api/v1/health/ready` over HTTPS, sign in, enroll the guest worker, and provision and start a test instance. A service status of Running alone does not confirm database readiness.
