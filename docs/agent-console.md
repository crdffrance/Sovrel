# Connect an agent to Sovrel Console

[Getting started](../README.md#sovrel-console) · [Test the connection](#check-the-connection) · [Permissions](#local-controls) · [Updates](#agent-updates)

To install the console server, see the [French installation and user guide](sovrel-console/README.md).

Use this guide if your organization already runs Sovrel Console. The desktop and CLI packages include the agent. Console pairing is optional. Local schedules and backups work without a console. An upgrade does not enroll a new device. Existing pairings keep their permissions, including individual refusals.

**New standard connections from v0.4.3 onward** enable all five agent controls and allow schedule proposals for the plans you select. Use `sovrel agent pair --monitor` for a read-only connection. No new folder is delegated automatically. The agent still checks local policy before applying a request. Released versions through v0.4.2 default to monitoring.

## Pair an installed agent

1. Use the current stable CLI and background agent. The instructions below assume v0.4.3 or later. Let any active backup finish before restarting an older agent. Check `sovrel version`, `sovrel agent status` and `sovrel plan list` for the profile you want to monitor.
2. Sign in to your trusted Sovrel Console and choose **Servers → Pair an agent**. Copy the full command for this device. The invitation expires after five minutes and can be used once. Keep it private.
3. Run **only the short command** from the table below. Paste the invitation command at Sovrel's hidden prompt, then clear the clipboard. Sovrel parses the invitation without executing it. Running the invitation directly in a shell can expose the token in command history and process listings.
4. Check the displayed server address and the agent CA's SHA-256 fingerprint with your administrator over an independent channel. Cancel if they do not match. Review the displayed permissions and approve only the initialized plans you want to share.
5. Compare the 12 characters shown on the device and in the console before approving the request. The running agent detects the association automatically. Check the connection on the device.

| Profile | Start pairing |
| --- | --- |
| Windows, elevated PowerShell | `& "$env:ProgramFiles\Sovrel\sovrel.exe" agent pair` |
| macOS system | `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' agent pair` |
| Linux system | `sudo sovrel agent pair` |
| Personal macOS or Linux | `sovrel agent pair` as the plan owner |
| Synology DSM | `sudo /volume1/sovrel-admin/bin/sovrel agent pair` |

For a custom profile, insert `--config /absolute/path/config.yaml` before `agent`. Use the same profile and account for all commands. Pair the agent profile once and select plans during pairing. Do not use `--plan` to pair.

## Check the connection

| Command | Result |
| --- | --- |
| `sovrel agent connection` | Read the local pairing state, last successful sync, access mode and certificate expiry. |
| `sovrel agent connection --test` | Authenticate and send a status report. This can renew the client certificate. The test itself does not apply remote proposals. |
| `sovrel agent connection --reconcile` | With Console 2.2.1 or later, confirm plans removed locally and detach only those references from this pairing. Check active plans with `sovrel plan list` afterward. |
| `sovrel agent permissions` | List the selected plans and any delegated permissions. |
| `sovrel agent unpair` | Remove the local connection. Also revoke the device in the console. |

The agent makes outbound HTTPS connections on TCP 9445 for enrollment and 9444 for synchronization. No inbound port is needed. It verifies the pinned agent authority and server name, uses TLS 1.3 with X25519MLKEM768, and authenticates subsequent exchanges with a local ML-DSA-65 identity. The browser's CA and the agent CA are separate. Protect the private file next to the profile, `config.yaml.connection`.

If contact fails, check the device clock, server address, access rules, certificate expiry and revocation status. Retries back off from 10 seconds to five minutes. Local scheduling continues. For an expired or compromised identity, revoke it, unpair locally and request a new invitation.

## Console 2.0

**Overview** shows online servers, recent points, transfers over 30 UTC days and alerts. Upload totals count bytes sent. They do not measure storage consumed. **Servers → Open** lists jobs and the last reported point per source. Select several jobs to request a single signed backup or create a schedule. Select a colored day for run details. Grey means there is no report for that source on that UTC date. An orange or red day can include a later successful retry.

**History** lists reported points for up to 90 days. Check availability on the device because retention can remove a point. Choose **Review → Prepare local restore** to copy a command, review the path and use a new empty directory. The console never executes the restore. **Settings** on the server page groups scheduling, logs, storage, diagnostics, security and updates.

### Optional private metadata

Upgrade the console first. These controls are off by default and remain off after `agent control all on` unless previously enabled. They apply across the managed paired plans. A monitoring-only connection cannot grant them. Run only the command you need on the device, as its plan owner.

- `sovrel agent control details on` enables full paths, database and table names and read-only exploration together. Run it locally only if administrators should receive all three permissions for every managed plan in this profile. `sovrel agent control details off` revokes all three, including any previously enabled individually. This does not add delegated directories or grant new backup actions.
- `sovrel agent control names on` shares folder basenames and database names with administrators. If names might disclose confidential information, keep this off and label individual jobs instead.
- `sovrel agent control names full` shows absolute source paths such as `/var/www` together with database names and engines. For a table-specific backup, enable `sovrel agent control tables on` too to display the table. Use `names on` to return to short names or `names off` to hide both. Existing permissions never expand on upgrade. This setting grants no additional folder access.
- `sovrel agent control explore on` allows administrators to request listings of delegated folders, local SQL databases and tables, and file names and sizes inside reported snapshots of current jobs. A listing can reveal sensitive names. SQL discovery uses local socket clients and simple identifiers. PostgreSQL table discovery covers the public schema. No file content, query results from application tables, arbitrary shell commands or repository keys are exchanged.

With Console 2.1 and agent 0.9, an administrator with a fresh session can confirm the availability of a known restore point. The agent checks the authenticated manifest header against the requested host and job. This is not a full verification or a restore test.

Sharing relative paths of omitted entries requires a second, explicit choice on the agent. Enable `sovrel agent control explore on` first, then `sovrel agent control omissions on`. Neither `all on` nor `details on` grants this additional permission. Run `sovrel agent control omissions off` to revoke it and invalidate outstanding catalog requests. Disabling exploration also revokes this permission. Older agents may return an unconfirmed result. An unavailable response does not imply a missing backup.

Use `off` to revoke a control. Shared source details are available to administrators for up to five minutes after the last report. They can appear in terminal copies or exports. A legacy console may show only short names. The agent checks signed requests against the plan, permission and a 90-second deadline. Administrators can prepare SQL jobs or file jobs with exclusions in **Add source**. Review and run the generated commands locally. A selected table becomes its own job. Select the entire database for a single export. Delegated folder proposals can be sent directly to the agent. A proposed frequency applies to the whole plan.

## Read live activity and alerts

The live terminal can show current counters even when the CLI is quiet. Reused content can advance with zero bytes uploaded. While totals are unknown, the console leaves the percentage and remaining time blank. Counters belong to the current run and are separate from copied logs.

With discovery enabled, Linux agents report a count of visible MySQL and MariaDB server processes, capped at 1,024 and refreshed at most once a minute. It is a hint. Check each local or containerized instance separately. This check opens no SQL connection and does not configure a backup.

A file that disappears during reading or a `.tmp` or `.log` file that still changes after retry stays in the omission count. If these are the only omissions, they are informational. The point remains partial. Access failures and overdue complete backups still require attention. A new attempt keeps the previous failure visible until coverage is confirmed. Update history preserves failed requests even after another version reports in.

## Check your first backup

Open **Servers → Devices**, find your computer and choose **Open**. Check the last contact, plan names and next run against the local agent. An online device can still have an overdue or partial backup.

| What you see | Next step |
| --- | --- |
| The device is missing | Check the profile, pending approval and matching code. Run `sovrel agent connection --test` under the plan owner’s account. |
| The device is online but has no complete point | Check the schedule and last result. Start a backup locally, or use **Back up now** with the appropriate permission. |
| A backup is partial | Inspect omitted files locally. Correct access, rerun and check for a newer complete point. |
| A control is missing | Check your console role and `sovrel agent permissions` on the device. Only grant the action you need. |
| An update is pending | Check the rollout window and local update policy. Let active operations finish. |

Review **Alerts** after the next scheduled run. Clearing an alert does not recover an omitted file. Confirm recovery by [restoring a file](../README.md#first-backup-and-restore) on the device.

## What the console receives

The agent reports device and plan names, platform, version, schedule, protection and retention information, activity counters, restore point identifiers and limited task history. Backup contents, repository credentials, private recovery keys and raw logs stay off the console. Use non-sensitive plan names.

From v0.4.0, use a console that supports live agent reports. Reports include job types and opaque identifiers, optional labels, operation stages, transfer statistics, skipped item counts, failure categories, restore test results, cache disk space, time zone offsets and certificate expiry. The live feed sends selected events with validated values. It cannot run shell commands. Choose labels that reveal no private information.

### Add a folder on a paired machine

Run `sovrel backup files --path /srv/photos` to save a new folder and back it up. Use `--configure` to save it for later, or run `sovrel source add /srv/photos`. The updated CLI keeps the plan paired on Linux, macOS and Windows. Select the same profile and plan as the running agent. A dry run changes nothing.

The CLI checks that the previous configuration was approved and that the only change is the requested folder. The console retains its existing visibility and management permissions. Adding a local folder does not authorize the console to add subfolders. Requests signed for the old source list cannot run against the new list. A pending policy proposal for the previous list must be submitted again.

If an older CLI already added a folder and the console reports **Local configuration unavailable**, run `sovrel source add /srv/photos` again with the updated CLI and the exact folder path. This local confirmation does not run another backup. It works only for one last, automatically named folder with default options when removing that entry from the comparison reproduces the approved plan. The folder stays in the configuration. For other changes, review the local configuration and permissions before approving the plan again.

### Follow a CLI operation

Run the updated console, a paired background agent and the matching CLI. From the same local profile and plan, run `sovrel backup --all` or `sovrel backup JOB`, including over SSH. Open **Servers → Open** and select **Live CLI** as an administrator. The origin is **CLI**. Automatic jobs and requests signed by the console keep their own origin. There is no remote shell.

The same view covers `restore`, `verify`, `prune`, backup and cleanup previews, `snapshots`, `status` and file searches. It shows the current source, phase, available counters, throughput and estimated time when the total and rate are known. Estimates can change. Restore points are counted only after commit. A preview is not a successful backup or deletion. A manual operation does not fulfill a scheduled request.

The agent normally reports every two seconds. A short job may appear only in history. If the service stops or loses connectivity, the CLI continues locally. When a running backup is paired, open Live CLI using its original start time. Sharing begins after authorization. Earlier terminal lines stay private. During a network outage the sender retains up to 192 recent filtered lines in memory and retries unacknowledged batches while the command is alive. Lines expire after five minutes. Sequence numbers prevent duplicate display. A process exit discards the buffer. Recent operation results remain in the private journal for the next sync.

Automatic installation waits for an idle profile, including when a backup began before pairing. A busy timer retries on the next scheduled check. If another installer has already replaced the executable, the current supervisor keeps reporting **Update pending** until its workers finish. It accepts no new console jobs during that time. An agent that actually stops reporting still triggers the offline check.

The journal keeps 16 recent results per slot, with up to four concurrent invocations, and a heartbeat carries up to 32 recent results per plan. One operation per plan can be shown live at a time. An abandoned operation is marked interrupted when the agent observes its released process lock.

A CLI `sovrel status` query appears as **Checking repository status**. It reads committed snapshot headers without taking the repository lock. A ready agent can accept a backup during the query. A backup takes display priority. Older agents that still lock the repository must finish first.

On S3, status checks the current object inventory and integrity warnings on every call. It reuses authenticated metadata for up to one day when the object revision, size and timestamp match. It does not check file pages or content. Run `sovrel verify --full` for an integrity check. If cleanup removes a snapshot during a query, status retries the listing once.

Only paired plan operations are shared. Offline recovery with a separate identity or phrase file, setup commands, shell input, CLI arguments, search terms, restore destinations and raw error text are excluded. Grant source and table visibility separately on the device. Install the console before upgrading agents. Older consoles can omit newer operation types.

### Live SQL table names

Upgrade the console first. Table names are hidden by default. To share them for subsequent SQL backups started by the agent or the CLI, run `sovrel agent control tables on` on the device. Administrators can see simple identifiers (up to 64 letters, digits, underscores or hyphens) in the live terminal. Other identifiers remain masked. This does not send rows or queries. Names can reveal internal information and may appear in copies and exports of the terminal.

Use `sovrel agent control tables off` to stop sharing. This cannot retract previously delivered lines. The `all on` command leaves this privacy choice unchanged, and `all off` revokes it.

### Partial backup alerts

Open **Servers → Open → Plan alerts** as a console administrator, or use **Plan alerts** on a partial backup alert. **Mute partial backup alerts** applies to everyone monitoring that plan. It leaves the restore point marked partial and keeps skipped item counts in history. Failed jobs, missed schedules and maximum age targets for **complete** points still apply. The plan status and the same all-jobs run no longer produce duplicate partial alerts.

## Agent updates

Install v0.4.2 or newer using the existing local updater or the full native installer. Older agents cannot receive remote update requests. Use the installed system profile, pair it, and keep the system agent running. Check the [machine update policy](cli.md#automatic-updates). A disabled policy, missing updater or personal profile cannot be overridden by the console.

On an existing device without update permission, run the matching command locally as administrator.

| Platform | Command |
| --- | --- |
| Windows, elevated PowerShell | `& "$env:ProgramFiles\Sovrel\sovrel.exe" agent control updates on` |
| macOS | `sudo "/Library/Application Support/Sovrel-System/bin/sovrel" agent control updates on` |
| Linux with systemd | `sudo sovrel agent control updates on` |

Use `agent control updates off` to revoke this permission. Local scheduled updates remain independent. A local grant permits checking for the newest compatible signed release on the existing channel. The console cannot supply an executable, address, release tag or shell command.

In **Servers**, open the machine and choose **Settings → Update**, or open **Servers → Updates → Update all agents** to select a project and machines. Choose the number per wave, a local start time and a window from 5 minutes to 24 hours. An administrator with a recent login confirms with a fresh authenticator code. Scheduled requests survive sign-out. Cancel pending requests in the console to stop future launches.

If the agent is busy or offline, choose **When available**. The default window is 24 hours and you can shorten it before confirmation. This schedules one request. It does not extend an existing signature or repeat a failed installation. If the agent reports a specific cause, check the latest request for details. The diagnostic uses a fixed code and contains no local path or service log.

On Linux, the full installer registers a dedicated systemd path and service for signed requests. The existing timer remains separate. Older installs still use the previous systemd service until you run the full installer. The worker rechecks local permission and the channel before applying the release. A timer and a console action cannot install simultaneously.

The window limits when an idle agent can accept an update. A running installation can finish later. Each wave waits for the preceding agents to report an up-to-date installation or reconnect on the new version. Failures and missing confirmations stop later waves. Review the history and resolve the problem before scheduling a new rollout. Existing backups and restores take priority. Failed executable health checks trigger local rollback. A missing heartbeat alone does not trigger a downgrade. An open desktop app uses the installed version on its next launch.

## Local controls

Run `sovrel agent control` on the paired device. It lists the grants for this profile and the local job numbers within each selected plan. Use `sovrel agent control FEATURE on` to grant access and `sovrel agent control FEATURE off` to withdraw it. Each grant applies across the paired plans. A running operation can finish after you withdraw permission.

Use `sovrel agent control all on` or `sovrel agent control all off` to change the five controls together. Enabling generates fresh request permissions. This changes neither the local updater channel nor the pairing mode for plan edits. To remove *all* remote access, unpair the device and revoke its certificate.

| Feature | What it allows | New standard pairing |
| --- | --- | --- |
| `updates` | Request a signed update on the installed system channel. | On |
| `schedules` | Signed per-job schedules and file change triggers, separate from plan edits. | On |
| `immediate` | Signed, short-lived backup requests for existing jobs, optionally followed by restore sampling. | On |
| `protection` | With immediate access, protect newly created points from local cleanup for 24 hours. | On |
| `discovery` | Report hints about installed services based on known local paths. | On |

For example, `sovrel agent control label default 1 Photos` shares the label **Photos** for job 1 of the default plan. Use `sovrel agent control label default 1 --clear` to remove it. Check the job number before assigning a label. Review both plan editing rights and grants with `sovrel agent permissions`.

## Optional management

With `--monitor` the agent rejects plan edits and starts with all five controls disabled. You can still grant individual controls locally.

To also delegate specific directories, use `sovrel agent pair --manage` locally before pasting an invitation. The console can propose schedules and subfolders beneath explicitly authorized directory aliases. Leave the list blank to grant no additional directories. Choose dedicated roots that exclude secrets. The console can see granted aliases and the relative paths of delegated folders. The agent checks signed proposals against local permissions and waits for a successful scheduled cycle before activating changes. A locally disabled task stays disabled.

For example, authorize `media=/srv/media` at pairing. In **Servers → Open → Add source → Folders**, choose `media` and enter `photos/2026`. Submit the proposal and check `sovrel agent permissions` on the server. Once applied, the folder joins the **next** scheduled full-plan backup. Check `sovrel list files` for its active job name. Confirm that it has a restore point with [the server CLI](cli.md#browse-and-restore-a-folder).

Changing modes requires a new pairing. Revoking a certificate stops future communication. Unpair locally as well to block activation of pending changes. Previously applied schedules and folders stay active. Review them before removing any delegated coverage.

### Removed plans

An agent running 1.0.1 reports a removed plan only when its private removal marker exists and its active configuration is absent. Console 2.2.1 closes that plan’s alerts and cancels its expected deadlines while retaining historical events. A missing file by itself leaves the alert open.

Use `sovrel agent connection --reconcile` on the original profile to stop advertising retired plans after the console acknowledges them. This does not restore deleted plans or enable future backups. A machine can remain connected with no active plans. If a valid plan is missing, check its configuration and permissions before making any changes.

## Protection in Console 2.3

A protected plan needs fresh backups and a recent full or SQL restore drill for the **latest point of every current job**. A new point needs its own proof. Sample checks and older drills are useful but cannot certify it. See [full restore drills](cli.md#full-restore-drills) before scheduling them. Missing evidence can require attention without indicating corruption. Review omissions, deadlines, cache forecasts and the cause shown on the alert before taking action. Lost history can only be acknowledged locally with the original profile.
