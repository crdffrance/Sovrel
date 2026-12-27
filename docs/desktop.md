# CRDF Sovrel desktop guide

[Documentation](README.md) · [First backup](getting-started.md) · [Troubleshooting](troubleshooting.md) · [Screenshots](screenshots/README.md)

Install the package for your operating system and open **CRDF Sovrel** from the Windows Start menu, macOS Applications, or the Linux application menu. Follow the [first backup and restore](getting-started.md#using-the-desktop-app) walkthrough to create a plan and test a restore. **About**, beside **Settings**, shows the installed version and links to the CRDF website.

| I need to… | Open |
| --- | --- |
| Change sources or add a database | **Edit plan → Sources** · [SQL jobs](#back-up-a-database) |
| Change the next backup | **Edit plan → Schedule** · [Timing and intervals](#schedule-a-plan) |
| Check whether a file can be recovered | **Restore** · [Find and restore files](#find-and-restore-files) |
| Check recovery after losing the device | **Plans → Integrity → Test my restore** · [Recovery methods](#test-a-restore) |
| Explain a warning | **Activity** · [Review logs](#copy-logs-for-troubleshooting) |

## Plan status and recovery

In **Edit plan → Sources → System backups**, name the job and select a capture type. The available choices depend on the operating system. Read the [prerequisites and recovery steps](system-recovery.md) before adding an image, volume or virtual machine. Adding a job includes it in future plan runs.

For a file that still exists, choose **Restore with CRDF Sovrel…** in Windows Explorer (under **Show more options** on Windows 11) or in **Services** in Finder. This requires the updated installer. On Windows, opening a protected system plan requires administrator approval. If you cancel, the system profile stays closed. The request waits for the desktop to be unlocked. Only matching paths under configured roots are searched. Select a version and check the plan, timestamp and short point ID. Choose an existing output folder, edit the filename if needed and press **Save**. **Cancel** leaves the folder untouched. A conflict creates a numbered copy. Select **Open folder** in the confirmation, or **Open restored folder** in the Restore tab. This action restores file contents only. Use a standard restore for supported metadata. For a deleted or moved file, open **Restore** to browse earlier points.

To move files to a new computer, use **Open backup…** with the original location and phrase or recovery kit. Select one complete point, restore the entire point to a new folder and check **Set up backups on this computer after restoring**. After success, review the new plan. Check the files, select a separate destination, save the new recovery method and choose a schedule. Repeat for other jobs. The original credentials, cleanup rules, operating system and applications are not transferred. Keep the old repository until you have tested the new one.

In **Restore → Explore… → Compare**, select an earlier point from the same source. The list distinguishes new, modified and missing paths. An arrow marks a possible move when a unique regular file has identical content at a new path. This is an inference. Partial points and ambiguous matches stay separate. Select a row to see the full path.

Choose **Settings → Desktop → Plan view** to show or hide technical details. **Estimate size** scans the folders selected in the setup assistant. The result is a logical input size before compression and deduplication. Recheck skipped paths and allow space for metadata, history and temporary files.

The plan shows the last 14 days of local activity. Select **Backup calendar** and click a date for the counts. Green marks a day with points, amber marks partial results and red calls attention to failures or alerts. Empty days have no recorded events. History is local to this installation and can be incomplete after migration. Browse **Restore** to confirm which points the destination holds.

Open **Overview** for a summary across plans. **Recovery checks** can independently check the stored phrase and allow repairs from a second copy during scheduled verification. Both switches start off. For a manual test, use **Test my restore → Test from the second copy only** with a phrase or kit. [Check requirements and repair limits](cli.md#recovery-without-this-computer).

Right-click a plan to see its encryption, compression and retention settings. **Edit plan → Maintenance** shows the encryption mode and lets you adjust compression and retention. The encryption mode comes from the repository's local metadata and is set when the repository is initialized.

### Test a restore

In **Plans**, select the plan and click **Test my restore** under **Integrity**. Allow enough space for the largest source in uncompressed form. Sovrel restores one job at a time in temporary storage, verifies the restored files and removes the test copies. Your source folders stay unchanged.

| Method | What the test checks |
| --- | --- |
| **Secret phrase** | Enter the original phrase of at least 24 characters. Sovrel opens the repository independently of the local vault. |
| **Recovery kit** | Choose the folder containing `private.json` and `fingerprint.txt`. This option is selected first on plans that use an automatically generated local secret. |
| **Local vault** | Test recovery using the files on this computer. A separate phrase or kit test is needed to check recovery after losing the computer. |

If a second copy is configured, select **Test from the second copy only** to test that destination with your phrase or kit. Click **Start test**. You can cancel the operation. A missing or incomplete latest point fails the test even if an older point is complete. Check **Activity** for the affected source, review omitted files in **Restore**, then run a fresh backup. Older complete points remain selectable.

[View the test dialog](screenshots/check-restore.png) · [See the French version](screenshots/check-restore-fr.png)

### Keep your recovery details

After creating a plan, Sovrel asks whether to open and save a separate copy of the recovery kit. **Not now** leaves the locally generated kit in place. If a plan has no recovery phrase, the assistant explains that the kit is required to recover after losing the computer.

To restore on another computer, open **Restore → Open backup…** and test the original destination. The assistant selects the phrase when the repository supports it and otherwise selects the recovery kit. You can also choose **Use the recovery kit instead**. Opening the backup lists its restore points without restoring files. Once the restore points open, the phrase is removed from the form state; the current read-only session keeps only the derived repository keys. Closing the recovery session drops its reference to those keys.

For a **local** destination, choose the same parent folder you picked at creation. Leave **Repository prefix** empty and click **Test backup location**. The assistant checks the folder itself first, then the standard `sovrel/<computer>/<date>-<suffix>` layout. One match fills the prefix. Multiple matches require a choice. The date in a folder name identifies repository creation. Select the actual restore date after unlocking the backup.

If you used a custom layout, select the folder containing `repo/recovery-v1` or enter the original prefix. An explicit prefix is always respected. Discovery is limited to 512 directory entries under `sovrel`. It never searches unrelated folders or lists remote buckets.

Before writing restored files, Sovrel shows the selected restore point, file or folder, and destination. The confirmation warns that restored files are readable there, explains that a new restore uses a new or empty folder, and identifies omitted entries in a partial restore point. An interrupted restore may resume only in its matching destination.

## Protection history

**Plans → Overview** reads only local plan state. Choose 7, 30 or 90 calendar days. Bars show bytes uploaded each day, including metadata. Reuse and compression savings are separate counters. The numbers cover backups recorded on this installation since the feature was enabled. They do not measure the current size or invoice of the remote bucket.

- **Automation** pauses the next scheduled operations for 1, 4 or 24 hours. An active task continues. Select **Resume now** to end a pause. You can also enable [drive reconnection, change monitoring and resource limits](cli.md#additional-agent-controls).
- **Diagnostics** checks whether the desktop account can open each source directory and list its contents, then checks the destination. The agent may use a different account. Use **Start background agent** to request a service repair if the worker has stopped. Confirm system requests only when you started the action.
- [**Test my restore**](#test-a-restore) checks the latest point of every configured job. Close other maintenance tasks first. Database restores produce SQL files. Use the [isolated SQL drill](cli.md#full-restore-drills) to test an import.
- **Review changes** shows the affected snapshot ID. Compare it to a known good point before confirming. [Cleanup rules](cli.md#unusual-changes) explain the thresholds and limits.
- **Settings → Notifications → Quiet hours** suppresses ordinary system notifications during the selected local time window. Activity remains visible. Test notifications can still be sent.

## Back up a database

Open **Edit plan → Sources → Databases** and enter a backup name, engine, database, host, user and password. Desktop jobs store credentials in a private client file and use `transaction` by default, even on localhost. This mode requires InnoDB tables. The v0.1.52 `best-effort` default applies to new CLI jobs using a local Unix socket. See [SQL setup, consistency modes and restore tests](cli.md#mariadb-and-mysql-databases).

## Linux desktop agent

A personal desktop plan runs under your own login. The system service has a separate configuration. Check your plan in a terminal in the same graphical session.

```sh
systemctl --user is-active sovrel-agent.service
sovrel agent status
```

If the user service is unavailable on Debian or Ubuntu, install the desktop dependencies with `sudo ./install.sh --desktop` from the extracted Linux archive. Sign out and back in, open **Plans** and click **Start agent**. Confirm that **Next backup** shows a date. A personal plan requires an active user service. Closing the window keeps the tray running. Signing out can end the user service.

The plan shows an unavailable agent immediately. System notifications allow 20 seconds for startup. An agent that remains stopped, an overdue complete backup and a failed backup each have their own message. A paused schedule does not trigger a stopped-agent notification.

If activation fails after setup, the backup plan is still saved. Copy its recovery kit to a safe place, use **Back up now** and restore a file. Check for a newer restore point after the first scheduled run.

## Schedule a plan

1. Select the plan in **Plans**, then open **Edit plan → Schedule**.
2. Turn on **Back up this plan automatically** and choose a frequency. Choose **Daily** to run at a local clock time in `HH:MM`. **Every 24 hours** follows an elapsed interval, which can shift the local hour at daylight saving changes. The editor displays translated presets and also accepts custom intervals such as `3h45m`.
3. Open **Integrity and retention schedules** to set **Verify** and **Clean up** independently. Choose `off` to pause either task.

**Alert if no complete point for** controls the plan's freshness warning. **Automatic** uses twice the backup interval. Choose a fixed duration such as **24 hours** or **7 days**, or select **Off** to disable the warning. A partial backup does not clear the warning.

Valid changes save automatically. A short typing delay lets you finish an interval or a time before it is saved. **Done** applies a valid edit still waiting to be saved and closes the editor. If a value is invalid, the editor shows the error and keeps the previous saved settings. Starting the background agent can require system administrator approval.

Turn off **Back up this plan automatically** to pause future backups for that plan. Scheduled verification and cleanup follow their own settings. The agent stays idle for a plan when all three tasks are off. **Edit plan → Maintenance → Stop background agent…** stops automatic operations for this agent’s plans. The Maintenance tab shows the active account. Linux and macOS [system plans](cli.md#system-and-personal-plans) run separately from personal plans. Use **Cancel backup** to stop a backup already in progress.

### Read the next backup time

| What the plan shows | What it means |
| --- | --- |
| A date and time | The next scheduled backup in the computer's local time zone. The date refreshes as soon as the schedule is saved. An idle agent picks up changes in about a second. |
| **Retry at …** or **Retry due now** | The agent is retrying a failed backup. The first retry normally waits 15 minutes. Repeated network or missing-destination failures can extend that delay to two hours. Reconnecting a missing local destination can bring the retry forward. Open **Activity** for the reason. |
| **Repository in use** | A backup, restore or maintenance operation on this or another computer holds the repository lock. The agent waits 15 minutes before trying again. |
| **Due now** or **Due after the current agent task** | A backup is due. It can start once the agent is free. |
| **Automatic backups are paused for this plan** | The backup schedule for this plan is off. |
| **Background agent is off** | The plan has a saved backup schedule. Select **Start agent** in the **Next backup** card and approve the system prompt if it appears. |

On a headless system, `sovrel agent status` reports the same schedule and marks retries with `next_backup_is_retry=true`. If a Windows plan agent fails to start, Sovrel shows the recorded worker error or the current Task Scheduler status in the Plans view and in its local status. [Schedule and monitor from the CLI](cli.md#schedule-and-monitor)

A successful **Back up now** run for the whole plan resets its backup schedule. A partial backup or a backup of selected sources leaves the schedule in place.

## Copy logs for troubleshooting

1. Open **Activity**. Select a row to inspect an operation. **Needs attention** highlights a failure in red.
2. Click **Copy logs**. When **Logs copied** appears, paste the report into a support message or a text file.

The plain-text report includes the app version and platform, up to 60 recent operations across plans, and up to 1 MiB of the current desktop session log. The history includes reported results from scheduled tasks. The report marks older session entries that were trimmed. Review any local paths or server names before sharing it.

## Find and restore files

Large restore points show up to 4,096 matching entries per page. Use the arrows to change pages, or search for a folder or filename. Clearing a filter restores the unfiltered view. Selecting a folder includes its entire contents, even across pages. Check the selection before confirming. Cancelling a search leaves the backup intact.

The desktop keeps up to 16 MiB of page signatures in memory for repeated searches. Refreshing history resets them. Sovrel does not write a filename index to disk. A matching page still needs authentication. Restore validation is independent of browsing.

If a run omitted only transient files, its completion message includes the count. The point remains partial in the recovery history. Review omitted entries before restoring. An access error, a persistent lock, or a missed complete-backup objective still requires attention.

If the list fails to refresh, Sovrel clears the old selection to prevent a restore from stale results. Reconnect the original drive or share and click **Refresh**. Check **Activity → Session log** for details if the list stays empty. Choose the plan and date again before restoring.

A **partial** point is different. The repository is readable, but some files were omitted. Review **Omitted files**, fix access to the affected paths and back up again. If you need a missing file now, look for it in an earlier complete point. [See both warnings](screenshots/README.md#recovery-warnings).

Use the calendar beside the date filter to select a day in local time. Under **Explore…**, select an earlier point from the same host and job to compare contents, link targets and modes. The summary counts all differences and lists up to 500. Missing entries in a partial point may represent unreadable files.

Select a file before opening **Explore…** to see its versions or preview UTF-8 text, PNG or JPEG up to 1 MiB. The preview reads verified data into memory. Text is limited to the first 16 KiB and images to four million pixels. After a successful restore of at least 1 MiB, the selection can show a rough duration based on that transfer.

**Resume interrupted restore** reopens the most recent saved selection and folder for this plan. Sovrel validates the destination marker and asks for confirmation. If the shortcut is unavailable, including in an external recovery session, select the same point, paths and folder manually. **Checking restore destination** counts the entries inspected before writing resumes. The next progress bar tracks the files still to publish. Keep the folder private and leave hidden partial files in place. If you have edited a restored file, choose a fresh destination.


### File selection and filters

Use **Restore → Find across dates** to search the authenticated manifests. The search returns up to 250 file versions. Text filters recognize composed and decomposed accented characters. A selected result always refers to the original path stored in its restore point.

- To recover one file, select it. **Explore… → Save a copy…** opens the [copy dialog](screenshots/save-copy.png).
- To recover several items, click **Add to restore** for each one. The selection survives changes to the filter. Select an added path again and choose **Deselect** to remove it. Check the file count, total size and selected paths before confirming.
- If a filter hides a highlighted file that you did not explicitly add, select a visible item before restoring. Removing the last explicit selection also requires a fresh choice.
- **Select whole backup** clears the file filter and selects the entire point. Selecting a folder always includes its descendants, even when the filter hides them.

For a standard restore, choose a new or empty destination and confirm. To continue an interrupted restore, use the same point, selection and destination.

If an S3 key or SMB password changes, open **Edit plan → Maintenance → Reconnect account…**. Enter the replacement account and secret. Sovrel checks access and verifies that the location contains the plan's original repository before it saves the new credentials. For SMB, it also checks write access. This control does not move a repository.

## Use the tray or menu bar

The icon shows whether a backup is running or an operation needs attention. The backup badge rotates while animations are enabled. Open the menu on macOS to see the status, or hover over the icon on systems that show a tooltip.

On Linux, CRDF Sovrel checks that the desktop panel can display its tray icon. If the panel disappears while the window is hidden, the window returns. At sign-in, allow about 14 seconds for the panel to start. Without a tray, closing an idle window exits the desktop app. During a backup, restore or setup, the window reopens so you can see the result. Minimize it to keep it out of the way. The installed agent continues to run independently.

**Back up now** becomes **Cancel backup** while the desktop app or its agent is backing up. If more than one plan is running, choose the backup to cancel from the submenu. Cancellation leaves previous restore points and the schedule available. Open **Activity** to review the result.

Under **Settings → Desktop**, enable **Open CRDF Sovrel when I sign in** to start the interface with your session. On macOS, enable **Show CRDF Sovrel in the Dock** to add a Dock icon to the menu-bar icon. The installed background agent runs scheduled work with the app window closed.

Choose **Language** in the same tab, then quit and reopen Sovrel. The desktop interface supports English, French, Spanish, German, Italian, Portuguese, Dutch, Polish, Swedish and Ukrainian. Command-line output and diagnostic logs are in English.

Use **Settings → Notifications** to choose system alerts and **Send test notification** to check delivery. Use **Settings → Updates** to choose the Stable or Preview channel, check for updates, or enable automatic installation of signed updates when the app and agent are idle.

On macOS, the installer keeps the CLI and desktop bundle under `/Library/Application Support/Sovrel-System`, where other accounts cannot replace them. The Finder app in `/Applications` and the optional CLI in `/usr/local/bin` are presentation links. The system agent and automatic updater use only the protected binaries, so they can run even when `/Applications` is group-writable. Plans created in this desktop app run under your signed-in account; the separate root system agent manages plans created with `sudo` and the full protected CLI path. Root cannot bypass macOS privacy controls: grant Full Disk Access to the protected CLI when a plan reads protected folders, then test a backup and restore. An upgrade from an older app location may trigger one new macOS folder-access prompt; repeated prompts during later backups indicate a permissions problem.

Saving a schedule and starting the personal agent are separate steps. If the schedule is saved but the agent is stopped, choose **Start agent** on the plan and approve the macOS prompt. Sovrel can re-register a known personal service that failed to launch after an upgrade. It checks for a process again before unloading the failed service and waits for launchd to report a running process. Check **Next backup** on the plan to confirm scheduling. If you cancel the prompt, your schedule stays saved and you can retry later.

After an interactive update or rollback, Sovrel asks macOS to reopen the installed app through Launch Services. If an older release repeatedly asks for access under the name **Sovrel.previous**, do not grant the rollback copy extra permissions. Let the current operation finish, or cancel it from Sovrel and wait for cancellation to complete. Choose **Quit CRDF Sovrel** in the menu bar, then reopen **Sovrel** from Applications. Closing the window alone keeps the old session running. Allow only the locations used by your plan and check the latest restore point for skipped files before relying on it.

If the Mac still has a regular `/Applications/Sovrel.app` and a CLI at `/usr/local/bin/sovrel`, its first update needs a one-time migration to this protected layout. **Settings → Install update** downloads the macOS package after verifying the release signature and SHA-256 checksum, then opens Apple's Installer for administrator approval. Complete the installation and reopen Sovrel. Existing plans and repositories are retained. Automatic desktop updates resume after this migration. If you are running an older Sovrel version whose update button reports a missing `/Library/Application Support/Sovrel-System/bin/sovrel`, download the universal macOS package from the [latest release](https://github.com/crdffrance/Sovrel/releases/latest) and run it once.

On Windows, the agent finishes active work before restarting to use an updated executable. An older desktop-writable profile also needs [administrator review and migration](cli.md#system-and-personal-plans) before automatic backups resume. The one-file Windows installer adds the Start menu shortcut. A direct ZIP/script installation omits the shortcut; open `C:\Program Files\Sovrel\Sovrel-GUI.exe` to launch the app.
