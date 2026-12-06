# Install the server on Windows

`ulm-server` runs on Windows 10, Windows 11 and Windows Server 2019 or newer (64-bit). This page installs it, starts it automatically with Windows, and opens it in the browser.

> **Good to know before you start**
> - The server runs fine on Windows, but the **agent** (which watches machines) runs on **Linux only**. A Windows server can watch your Linux servers, websites (uptime checks) and apps (OpenTelemetry), but not the Windows machine itself.
> - For a public service with HTTPS, Linux is the easier choice ([Install on Linux](/docs/install-linux)). Windows is fine for an office, a test setup, or behind IIS or another reverse proxy.

All commands below run in **PowerShell as administrator**: press **Start**, type `PowerShell`, right-click **Windows PowerShell** and choose **Run as administrator**. Run the commands one line at a time.

## 1. Get the program

You need `ulm-server-windows-amd64.exe`. The owner of Ulmetry builds it with `make release-windows` ([Commands](/docs/commands#building-releases)); it has the Linux agent installer built in. Create a folder and put it there, renamed to `ulm-server.exe`:

```powershell Windows
New-Item -ItemType Directory -Force C:\Ulmetry
Copy-Item .\ulm-server-windows-amd64.exe C:\Ulmetry\ulm-server.exe
Set-Location C:\Ulmetry
.\ulm-server.exe version
```

## 2. Create your account

```powershell Windows
.\ulm-server.exe init -data C:\Ulmetry\data -email you@example.com -org "My Company"
```

It prints your **password** (once) and an **ingest key** (`ulm_…`). Copy both somewhere safe.

## 3. Try it

```powershell Windows
.\ulm-server.exe serve -data C:\Ulmetry\data -listen :8080
```

Open `http://localhost:8080` in your browser and sign in. Press **Ctrl+C** in PowerShell to stop the server when you are done trying.

![The sign-in page](img/login.jpg)

## 4. Allow other computers to reach it

Windows Firewall blocks the port by default. To let your Linux servers' agents and other computers connect:

```powershell Windows
New-NetFirewallRule -DisplayName "Ulmetry" -Direction Inbound -Protocol TCP -LocalPort 8080 -Action Allow
```

Agents and browsers then use `http://<this-computer's-IP>:8080`. Find the IP address with `ipconfig`.

## 5. Settings

Windows reads Ulmetry's settings from **environment variables**. Set them once for the whole machine (they apply after the next start of the server):

```powershell Windows
[Environment]::SetEnvironmentVariable("ULM_PUBLIC_URL", "http://monitor.example.com:8080", "Machine")
[Environment]::SetEnvironmentVariable("ULM_BACKUP_DIR", "C:\Ulmetry\backups", "Machine")
# Optional: email for alerts, password resets and invitations
[Environment]::SetEnvironmentVariable("ULM_SMTP_HOST", "smtp.example.com", "Machine")
[Environment]::SetEnvironmentVariable("ULM_SMTP_PORT", "587", "Machine")
[Environment]::SetEnvironmentVariable("ULM_SMTP_USER", "alerts@example.com", "Machine")
[Environment]::SetEnvironmentVariable("ULM_SMTP_PASS", "the-smtp-password", "Machine")
[Environment]::SetEnvironmentVariable("ULM_SMTP_FROM", "alerts@example.com", "Machine")
```

Every setting from the Linux guide works the same way; the full list is in [Commands](/docs/commands#server-settings). For HTTPS directly on Windows, set `ULM_TLS_DOMAINS` and `ULM_TLS_EMAIL`, open ports 80 and 443 in the firewall, and start the server with `-listen :443`.

## 6. Start automatically with Windows

`ulm-server` is a normal program, so Windows' Task Scheduler starts it at boot and restarts it if it stops:

```powershell Windows
$action = New-ScheduledTaskAction -Execute "C:\Ulmetry\ulm-server.exe" -Argument "serve -data C:\Ulmetry\data -listen :8080" -WorkingDirectory "C:\Ulmetry"
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero)
Register-ScheduledTask -TaskName "Ulmetry" -Action $action -Trigger $trigger -Principal $principal -Settings $settings
Start-ScheduledTask -TaskName "Ulmetry"
```

Check that it runs:

```powershell Windows
Get-ScheduledTask -TaskName "Ulmetry" | Select-Object TaskName, State
Get-Process ulm-server
```

Stop, start or remove it:

```powershell Windows
Stop-ScheduledTask -TaskName "Ulmetry"
Start-ScheduledTask -TaskName "Ulmetry"
Unregister-ScheduledTask -TaskName "Ulmetry" -Confirm:$false
```

## 7. Next steps

1. **Watch your Linux servers:** in the dashboard open **Setup**, copy the install command and run it on each Linux server ([Install the agent](/docs/agents)). Use `http://<this-computer's-IP>:8080` as the address.
2. **Add a licence key** under **Admin → Licence** ([Self-hosted customer guide](/docs/self-hosted)).
3. **Explore Admin:** [Super-admin guide](/docs/super-admin).

## Upgrade

```powershell Windows
Stop-ScheduledTask -TaskName "Ulmetry"
Copy-Item .\ulm-server-windows-amd64.exe C:\Ulmetry\ulm-server.exe -Force
Start-ScheduledTask -TaskName "Ulmetry"
```

## Watching the Windows machine itself

The agent reads Linux system files, so it cannot run on Windows. Options:

- **WSL (Windows Subsystem for Linux):** an agent inside WSL reports the WSL Linux system, not Windows itself. Good for development only.
- **Uptime checks** from Ulmetry: check that the machine's websites or ports answer ([Uptime and alerts](/docs/uptime-alerts)).
- **OpenTelemetry** in your apps on Windows sends request traces and logs ([Apps](/docs/apps)).
