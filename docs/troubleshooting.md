# Troubleshooting backups and restores

[Documentation](README.md) · [Partial backup](#partial-backup) · [SQL queue](#waiting-for-another-sql-export) · [Slow backup](#slow-backup-or-zero-bytes-sent) · [Console](#console-and-agent) · [Recovery](#missing-restore-points)

## Start with the affected job

Check the machine, plan, source and time of the run. In **Activity**, open the run and find the first warning or error. The last line can be a summary. For a terminal session, use the [same account and profile](cli.md#system-and-personal-plans) that ran the job.

| Question | Command | Evidence |
| --- | --- | --- |
| Is the agent scheduled? | `sovrel agent status` | Running state, intervals and last complete plan run |
| Can I check locally while storage is offline? | `sovrel status --local` | Local state only. Expect `repository_checked=false`. |
| What did the repository record? | `sovrel status` | Recent committed points and verification state |
| Which versions can I browse? | `sovrel restore list` | Snapshot IDs, dates, hosts and job names |

A plan can publish points for several folders before a later database job stops. Check the point for each affected job. A successful folder retry alone does not establish that the whole plan ran successfully.

## Partial backup

Open **Restore**, select the point and review **Omitted files**. For a missing file, inspect an earlier complete point and recover a copy to a different directory.

| Cause | What to do |
| --- | --- |
| File disappeared during reading, or a `.tmp` or `.log` file kept changing after retry | Check whether the file matters. If it does, repeat the backup once the writer has finished. These omissions can appear as information in the console. |
| File or directory locked | Identify the application using it. Arrange a quiet period or use a supported application export. [Locked item alerts](agent-console.md#partial-backup-alerts) are a separate preference. |
| Access denied | Check the account running the agent and grant the access it needs. On macOS, check the permissions of the actual app or system CLI. |
| Upload or integrity failure | Read the first error, verify the destination and preserve existing copies. Investigate before running cleanup or attempting [repair](cli.md#repair-from-a-second-copy). |

Even informational omissions stay in the point history. The last complete backup date advances only after a complete run. [How Sovrel handles changing files](repositories.md#files-that-change-during-backup)

## Waiting for another SQL export

`Waiting for another SQL export to finish … No database connection opened.` means the job is waiting for a local export slot. This attempt has yet to connect to the database. It may already hold the repository lock.

1. Check other scheduled and manual exports on the host. The default queue file is `sql-export.lock` under `cache_dir`. A configured `sql_export_lock` can also coordinate other plans and external exporters.
2. On Linux, run `sudo lslocks --notruncate -o COMMAND,PID,TYPE,MODE,PATH`. Match the complete path and inspect the holder with `ps -p PID -o pid,ppid,etime,comm`, replacing `PID` with its process ID. The presence of the file alone says nothing about who holds it.
3. Let active work finish. If you need to cancel your own foreground wait, press **Ctrl+C** once and wait for the command to return. Keep the queue file in place. `sovrel unlock` acts on a different lock.
4. Once the slot is free, check `sovrel database list` and rerun only the affected job, for example `sovrel backup application-db`. Confirm a new ID with `sovrel restore list`.

The database export finishing is an intermediate step. Wait for **Snapshot saved**. Use [staged export recovery](cli.md#staging-and-resuming-sql-exports) only when a completed stage is available. [SQL queue configuration](cli.md#monitor-and-coordinate-sql-exports)

## Slow backup or zero bytes sent

| Progress display | How to read it |
| --- | --- |
| Synchronizing backup indexes | Sovrel is reading repository indexes to find reusable data. The count refers to indexes across the repository. Even a small new source can share a large repository. |
| Files increase and `sent` stays at zero | Look at reused bytes and metadata. Previously stored content can be reused while a new point still needs metadata. |
| Fewer cache hits after an upgrade | A cache miss can cause a source read. Compare **reused bytes**, **new bytes** and **uploaded content** on the same job. Compression also affects the upload size. |
| Percentage or ETA is missing | The total may be unknown. An estimate can change as the scan progresses. During SQL export the ETA covers the export phase only. |
| Processing a pack | Check upload and verification progress over several intervals. A short pause in file counting can occur while a pack is uploaded and read back. |

[Progress counters](cli.md#follow-a-backup) · [Cache behavior](repositories.md#performance-and-caches) · [Measure performance on generated data](cli.md#measure-backup-and-restore-performance)

## Console and agent

**Online with no recent backup.** Online confirms communication. Check the last complete point and schedule for the correct plan. Run `sovrel agent connection` and `sovrel agent permissions` on the device. Confirm the CLI uses the paired profile. A personal macOS plan and a system plan can exist on the same computer.

**CLI activity is missing.** Check [which operations are reported](agent-console.md#follow-a-cli-operation). Use `sovrel agent connection --test` to authenticate and send a fresh report. Compare the latest contact time with the run time.

**An update is waiting.** Check the deployment window, wave and local policy. Let backups and restores finish. Compare `sovrel version` with the running version reported by the console. `sovrel update --check` only checks availability. A local installation before dispatch can leave a deployment without confirmation. [Update rollout states](agent-console.md#agent-updates)

**A Windows profile needs administrator review.** Wait for active operations to finish and follow the [profile migration steps](cli.md#system-and-personal-plans), including the required restart. Confirm the agent is actually running afterwards.

## Missing restore points

Check the original disk or share, S3 bucket and prefix, profile, job and host. Reconnect storage and refresh the list. A console history entry records a report and may outlive retention. Avoid initializing a repository or running cleanup while investigating.

If the original machine is gone, follow [recovery from another machine](cli.md#recover-from-another-machine). To [resume an interrupted restore](cli.md#interrupted-transfers-and-restore-tests), keep the same point ID, selection and destination. Compare recovered data with a known good copy before replacing anything.

## Share a diagnostic report

Include the OS, Sovrel version, operation, time with time zone, storage type and first relevant error. Use [Copy logs](desktop.md#copy-logs-for-troubleshooting) and review the result before sharing. Remove private paths and identifiers as needed. Keep credentials, configuration files, recovery material and pairing invitations private.
