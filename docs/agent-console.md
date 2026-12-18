# Connect an agent to Sovrel Console

Console pairing is optional. Local schedules and backups work without a console. An upgrade does not enroll a new device. Review existing managed pairings after updating. They allow per-job schedules by default. Immediate backups require a separate local grant.

## Pair an installed agent

1. Update the CLI and the background agent to v0.2.7 or later. Let any active backup finish before restarting an older agent. Check `sovrel version`, `sovrel agent status` and `sovrel plan list` for the profile you want to monitor.
2. Sign in to your trusted Sovrel Console and choose **Pair an agent**. Copy the full command for this device. The invitation expires after five minutes and can be used once. Keep it private.
3. Run **only the short command** from the table below. Paste the invitation command at Sovrel's hidden prompt, then clear the clipboard. Sovrel parses the invitation without executing it. Running the invitation directly in a shell can expose the token in command history and process listings.
4. Check the displayed server address and the agent CA's SHA-256 fingerprint with your administrator over an independent channel. Cancel if they do not match. Select only the initialized plans you want to report.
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
| `sovrel agent permissions` | List the selected plans and any delegated permissions. |
| `sovrel agent unpair` | Remove the local connection. Also revoke the device in the console. |

The agent makes outbound HTTPS connections on TCP 9445 for enrollment and 9444 for synchronization. No inbound port is needed. It verifies the pinned agent authority and server name, uses TLS 1.3 with X25519MLKEM768, and authenticates subsequent exchanges with a local ML-DSA-65 identity. The browser's CA and the agent CA are separate. Protect the private file next to the profile, `config.yaml.connection`.

If contact fails, check the device clock, server address, access rules, certificate expiry and revocation status. Retries back off from 10 seconds to five minutes. Local scheduling continues. For an expired or compromised identity, revoke it, unpair locally and request a new invitation.

## What the console receives

The agent reports device and plan names, platform, version, schedule, protection and retention information, activity counters, restore point identifiers and limited task history. Backup contents, repository credentials, private recovery keys, database names and raw logs stay off the console. Use non-sensitive plan names.

From v0.4.0, use a console that supports live agent reports. Reports include job types and opaque identifiers, optional labels, operation stages, transfer statistics, skipped item counts, failure categories, restore test results, cache disk space, time zone offsets and certificate expiry. The live feed sends selected events with validated values. It cannot run shell commands. Choose labels that reveal no private information.

## Agent updates

Install v0.4.2 or newer using the existing local updater or the full native installer. Older agents cannot receive remote update requests. Use the installed system profile, pair it, and keep the system agent running. Check the [machine update policy](cli.md#automatic-updates). A disabled policy, missing updater or personal profile cannot be overridden by the console.

Run the appropriate command locally as administrator to allow update requests.

| Platform | Command |
| --- | --- |
| Windows, elevated PowerShell | `& "$env:ProgramFiles\Sovrel\sovrel.exe" agent control updates on` |
| macOS | `sudo "/Library/Application Support/Sovrel-System/bin/sovrel" agent control updates on` |
| Linux with systemd | `sudo sovrel agent control updates on` |

Use `agent control updates off` to revoke this permission. It defaults to off, including for managed pairings. Local scheduled updates remain independent. A local grant permits checking for the newest compatible signed release on the existing channel. The console cannot supply an executable, address, release tag or shell command.

In **Servers**, select the agent's **Update** action for an immediate check, or **Update all agents** to select a project and machines. Choose the number per wave, a local start time and a window from 5 minutes to 24 hours. An administrator with a recent login confirms with a fresh authenticator code. Scheduled requests survive sign-out. Cancel pending requests in the console to stop future launches.

The window limits when an idle agent can accept an update. A running installation can finish later. Each wave waits for the preceding agents to report an up-to-date installation or reconnect on the new version. Failures and missing confirmations stop later waves. Review the history and resolve the problem before scheduling a new rollout. Existing backups and restores take priority. Failed executable health checks trigger local rollback. A missing heartbeat alone does not trigger a downgrade. An open desktop app uses the installed version on its next launch.

## Local controls

Run `sovrel agent control` on the paired device. It lists the grants for this profile and the local job numbers within each selected plan. Use `sovrel agent control FEATURE on` to grant access and `sovrel agent control FEATURE off` to withdraw it. Each grant applies across the paired plans. A running operation can finish after you withdraw permission.

| Feature | What it allows | Default |
| --- | --- | --- |
| `updates` | Request a signed update on the installed system channel. | Off |
| `schedules` | Signed per-job schedules and file change triggers, separate from plan edits. | Off for monitoring, on for managed pairings |
| `immediate` | Signed, short-lived backup requests for existing jobs, optionally followed by restore sampling. | Off |
| `protection` | With immediate access, protect newly created points from local cleanup for 24 hours. | Off |
| `discovery` | Report hints about installed services based on known local paths. | Off |

For example, `sovrel agent control label default 1 Photos` shares the label **Photos** for job 1 of the default plan. Use `sovrel agent control label default 1 --clear` to remove it. Check the job number before assigning a label. Review both plan editing rights and grants with `sovrel agent permissions`.

## Optional management

New associations default to monitoring only. In this mode the agent rejects edits to the plan. You can still grant the individual controls above locally.

To delegate management, use `sovrel agent pair --manage` locally before pasting an invitation. The console can propose schedules and subfolders beneath explicitly authorized directory aliases. Leave the list blank to grant no additional directories. Choose dedicated roots that exclude secrets. The console can see granted aliases and the relative paths of delegated folders. The agent checks signed proposals against local permissions and waits for a successful scheduled cycle before activating changes. A locally disabled task stays disabled.

Changing modes requires a new pairing. Revoking a certificate stops future communication. Unpair locally as well to block activation of pending changes. Previously applied schedules and folders stay active. Review them before removing any delegated coverage.
