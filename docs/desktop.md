# CRDF Sovrel desktop guide

[README](../README.md) · [CLI operations](cli.md) · [Screenshots](screenshots/README.md)

Install the package for your operating system and open **CRDF Sovrel** from the Windows Start menu, macOS Applications, or the Linux application menu. Follow the [first backup and restore](../README.md#first-backup-and-restore) walkthrough to create a plan and test a restore. **About**, beside **Settings**, shows the installed version and links to the CRDF website.

Right-click a plan to see its encryption, compression and retention settings. **Edit plan → Maintenance** shows the encryption mode and lets you adjust compression and retention. The encryption mode comes from the repository's local metadata and is set when the repository is initialized.

After creating a plan, Sovrel asks whether to open and save a separate copy of the recovery kit. **Not now** leaves the locally generated kit in place. If a plan has no recovery phrase, the assistant explains that the kit is required to recover after losing the computer.

To restore on another computer, open **Restore → Open backup…** and test the original destination. The assistant selects the phrase when the repository supports it and otherwise selects the recovery kit. You can also choose **Use the recovery kit instead**. Opening the backup lists its restore points without restoring files. Once the restore points open, the phrase is removed from the form state; the current read-only session keeps only the derived repository keys. Closing the recovery session drops its reference to those keys.

Before writing restored files, Sovrel shows the selected restore point, file or folder, and destination. The confirmation warns that restored files are readable there, explains that a new restore uses a new or empty folder, and identifies omitted entries in a partial restore point. An interrupted restore may resume only in its matching destination.

## Protection history

**Plans → Overview** reads only local plan state. Choose 7, 30 or 90 calendar days. Bars show bytes uploaded each day, including metadata. Reuse and compression savings are separate counters. The numbers cover backups recorded on this installation since the feature was enabled. They do not measure the current size or invoice of the remote bucket.

- **Automation** pauses the next scheduled operations for 1, 4 or 24 hours. An active task continues. Select **Resume now** to end a pause. You can also enable [drive reconnection, change monitoring and resource limits](cli.md#additional-agent-controls).
- **Diagnostics** checks whether the desktop account can open each source directory and list its contents, then checks the destination. The agent may use a different account. Use **Start background agent** to request a service repair if the worker has stopped. Confirm system requests only when you started the action.
- **Test my restore** accepts a secret phrase, recovery kit or local vault. The first two methods open the repository read-only and bypass the local vault and secret. Each configured job needs a complete latest point. The test restores one job at a time to temporary storage and checks the restored files. Keep enough free space for the largest job. Close other maintenance tasks first. Database restores produce SQL files. Use the [isolated SQL drill](cli.md#full-restore-drills) to test an import.
- **Review changes** shows the affected snapshot ID. Compare it to a known good point before confirming. [Cleanup rules](cli.md#unusual-changes) explain the thresholds and limits.
- **Settings → Notifications → Quiet hours** suppresses ordinary system notifications during the selected local time window. Activity remains visible. Test notifications can still be sent.

## Back up a database

Open **Edit plan → Sources → Databases** and enter a backup name, engine, database, host, user and password. Desktop jobs store credentials in a private client file and use `transaction` by default, even on localhost. This mode requires InnoDB tables. The v0.1.52 `best-effort` default applies to new CLI jobs using a local Unix socket. See [SQL setup, consistency modes and restore tests](cli.md#mariadb-and-mysql-databases).

## Schedule a plan

1. Select the plan in **Plans**, then open **Edit plan → Schedule**.
2. Turn on **Back up this plan automatically** and choose a frequency. **Daily at (local time)** appears for the `daily` frequency. Enter a time in `HH:MM`. An interval such as `6h` follows the agent's backup runs.
3. Open **Integrity and retention schedules** to set **Verify** and **Clean up** independently. Choose `off` to pause either task.

**Alert if no complete point for** controls the plan's freshness warning. `auto` means twice the backup interval; choose a duration such as `24h` or `7d`, or `off` to disable this warning. A partial backup does not clear the warning.

Valid changes save automatically. A short typing delay lets you finish an interval or a time before it is saved. **Done** applies a valid edit still waiting to be saved and closes the editor. If a value is invalid, the editor shows the error and keeps the previous saved settings. Starting the background agent can require system administrator approval.

Turn off **Back up this plan automatically** to pause future backups for that plan. Scheduled verification and cleanup follow their own settings. The agent stays idle for a plan when all three tasks are off. **Edit plan → Maintenance → Stop background agent…** stops automatic operations for this agent’s plans. The Maintenance tab shows the active account. Linux and macOS [system plans](cli.md#system-and-personal-plans) run separately from personal plans. Use **Cancel backup** to stop a backup already in progress.

### Read the next backup time

| What the plan shows | What it means |
| --- | --- |
| A date and time | The next scheduled backup in the computer's local time zone. The date refreshes as soon as the schedule is saved. An idle agent picks up changes in about a second. |
| **Retry at …** or **Retry due now** | The agent is retrying a failed backup. It waits 15 minutes after the failure. Open **Activity** for the reason. |
| **Repository in use** | A backup, restore or maintenance operation on this or another computer holds the repository lock. The agent waits 15 minutes before trying again. |
| **Due now** or **Due after the current agent task** | A backup is due. It can start once the agent is free. |
| **Automatic backups are paused for this plan** | The backup schedule for this plan is off. |
| **Background agent is off** | The plan has a saved backup schedule. Select **Start background agent** in the **Next backup** card and approve the system prompt if it appears. |

On a headless system, `sovrel agent status` reports the same schedule and marks retries with `next_backup_is_retry=true`. If a Windows plan agent fails to start, Sovrel shows the recorded worker error or the current Task Scheduler status in the Plans view and in its local status. [Schedule and monitor from the CLI](cli.md#schedule-and-monitor)

A successful **Back up now** run for the whole plan resets its backup schedule. A partial backup or a backup of selected sources leaves the schedule in place.

## Copy logs for troubleshooting

1. Open **Activity**. Select a row to inspect an operation. **Needs attention** highlights a failure in red.
2. Click **Copy logs**. When **Logs copied** appears, paste the report into a support message or a text file.

The plain-text report includes the app version and platform, up to 60 recent operations across plans, and up to 1 MiB of the current desktop session log. The history includes reported results from scheduled tasks. The report marks older session entries that were trimmed. Review any local paths or server names before sharing it.

## Find and restore files

Use the calendar beside the date filter to select a day in local time. Under **Explore…**, select an earlier point from the same host and job to compare contents, link targets and modes. The summary counts all differences and lists up to 500. Missing entries in a partial point may represent unreadable files.

Select a file before opening **Explore…** to see its versions or preview UTF-8 text, PNG or JPEG up to 1 MiB. The preview reads verified data into memory. Text is limited to the first 16 KiB and images to four million pixels. After a successful restore of at least 1 MiB, the selection can show a rough duration based on that transfer.

**Resume interrupted restore** reopens the most recent saved selection and folder for this plan. Sovrel validates the destination marker and asks for confirmation. If the shortcut is unavailable, including in an external recovery session, select the same point, paths and folder manually.


In **Restore**, use **Find across dates** to search file paths in every restore point. The search reads authenticated backup manifests and shows up to 250 matching file versions. Choose a result to open its restore point. To restore several items together, select each file or folder in the tree and click **Add to restore**; the summary shows the selected file count and size. Choose an empty destination and confirm the restore. If it is interrupted, choose the same point, selection and destination to continue.

If an S3 key or SMB password changes, open **Edit plan → Maintenance → Reconnect account…**. Enter the replacement account and secret. Sovrel checks access and verifies that the location contains the plan's original repository before it saves the new credentials. For SMB, it also checks write access. This control does not move a repository.

## Use the tray or menu bar

The icon shows whether a backup is running or an operation needs attention. The backup badge rotates while animations are enabled. Open the menu on macOS to see the status, or hover over the icon on systems that show a tooltip.

**Back up now** becomes **Cancel backup** while the desktop app or its agent is backing up. If more than one plan is running, choose the backup to cancel from the submenu. Cancellation leaves previous restore points and the schedule available. Open **Activity** to review the result.

Under **Settings → Desktop**, enable **Open CRDF Sovrel when I sign in** to start the interface with your session. On macOS, enable **Show CRDF Sovrel in the Dock** to add a Dock icon to the menu-bar icon. The installed background agent runs scheduled work with the app window closed.

Choose **Language** in the same tab, then quit and reopen Sovrel. The desktop interface supports English, French, Spanish, German, Italian, Portuguese, Dutch, Polish, Swedish and Ukrainian. Command-line output and diagnostic logs are in English.

Use **Settings → Notifications** to choose system alerts and **Send test notification** to check delivery. Use **Settings → Updates** to choose the Stable or Preview channel, check for updates, or enable automatic installation of signed updates when the app and agent are idle.

On macOS, the installer keeps the CLI and desktop bundle under `/Library/Application Support/Sovrel-System`, where other accounts cannot replace them. The Finder app in `/Applications` and the optional CLI in `/usr/local/bin` are presentation links. The system agent and automatic updater use only the protected binaries, so they can run even when `/Applications` is group-writable. Plans created in this desktop app run under your signed-in account; the separate root system agent manages plans created with `sudo` and the full protected CLI path. Root cannot bypass macOS privacy controls: grant Full Disk Access to the protected CLI when a plan reads protected folders, then test a backup and restore. An upgrade from an older app location may trigger one new macOS folder-access prompt; repeated prompts during later backups indicate a permissions problem.

Saving a schedule and starting the personal agent are separate steps. If the schedule is saved but the agent is stopped, choose **Start background agent** on the plan and approve the macOS prompt. Sovrel can re-register a known personal service that failed to launch after an upgrade. It checks for a process again before unloading the failed service and waits for launchd to report a running process. Check **Next backup** on the plan to confirm scheduling. If you cancel the prompt, your schedule stays saved and you can retry later.

After an interactive update or rollback, Sovrel asks macOS to reopen the installed app through Launch Services. If an older release repeatedly asks for access under the name **Sovrel.previous**, do not grant the rollback copy extra permissions. Let the current operation finish, or cancel it from Sovrel and wait for cancellation to complete. Choose **Quit CRDF Sovrel** in the menu bar, then reopen **Sovrel** from Applications. Closing the window alone keeps the old session running. Allow only the locations used by your plan and check the latest restore point for skipped files before relying on it.

If the Mac still has a regular `/Applications/Sovrel.app` and a CLI at `/usr/local/bin/sovrel`, its first update needs a one-time migration to this protected layout. **Settings → Install update** downloads the macOS package after verifying the release signature and SHA-256 checksum, then opens Apple's Installer for administrator approval. Complete the installation and reopen Sovrel. Existing plans and repositories are retained. Automatic desktop updates resume after this migration. If you are running an older Sovrel version whose update button reports a missing `/Library/Application Support/Sovrel-System/bin/sovrel`, download the universal macOS package from the [latest release](https://github.com/crdffrance/Sovrel/releases/latest) and run it once.

On Windows, the agent finishes active work before restarting to use an updated executable. An older desktop-writable profile also needs [administrator review and migration](cli.md#system-and-personal-plans) before automatic backups resume. The one-file Windows installer adds the Start menu shortcut. A direct ZIP/script installation omits the shortcut; open `C:\Program Files\Sovrel\Sovrel-GUI.exe` to launch the app.
