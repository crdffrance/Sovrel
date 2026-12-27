# Repository reference

[Documentation](README.md) · [First backup](getting-started.md) · [Troubleshooting](troubleshooting.md)

[Storage](#storage-and-access) · [Format](#version-1-format-and-guarantees) · [Verification](#verification-and-retention) · [Compatibility](#backup-and-restore-compatibility) · [Second copy](#append-only-replica)

## Storage and access

| Destination | Platforms | Check before the first backup |
| --- | --- | --- |
| Local folder | Windows, macOS, Linux and DSM | Separate storage, free space and write access for the agent account |
| S3-compatible bucket | Windows, macOS, Linux and DSM | Endpoint, region, dedicated prefix and conditional writes |
| Direct SMB | Windows and macOS | Share, subfolder, account and server support for signing |

The built-in SMB client supports SMB 3.1.1 and requires message signing. Use a server account with access to the share. Sovrel accepts a UNC path, `//server/share/folder`, or `smb://server/share/folder`, and accepts `DOMAIN\username` or a separate domain. A subfolder in the address becomes part of the repository location. **Find connected shares** in the desktop setup lists the computer's existing SMB connections.

Test a destination before creating the plan. For SMB, the backup test checks write access with a temporary file set to delete on close. A desktop recovery session checks read access, and **Edit plan → Maintenance → Test destination** authenticates the saved repository identity. Dedicated backup destinations should start empty. To reconnect an existing repository, use the original location and identity, or open it in the recovery assistant.

S3 uses HTTPS with certificate validation. Loopback HTTP is allowed for isolated test endpoints. The service must support conditional writes for repository locking. See [S3 permissions and configuration](cli.md#configure-s3-and-sources).

## Version 1 format and guarantees

Content-defined chunks have repository-specific HMAC identifiers. After optional Zstandard compression, chunks are stored in immutable objects under `packs/`. Authenticated indexes map chunks to those objects. A manifest records paths and metadata. A marker under `commits/` publishes the snapshot after new objects have been read back. The storage provider can still observe object names and sizes, transfer times, and volume of changes.

| Mode for new repositories | Properties |
| --- | --- |
| `aes-256-gcm` | Default. Authenticated encryption with 256-bit derived keys. |
| `xchacha20-poly1305` | Authenticated encryption with 256-bit derived keys, a 24-byte random nonce and an authenticated object header. |
| `off` | Content and metadata are stored in clear form. A keyed tag still authenticates stored objects. Desktop plans without a phrase need the recovery kit for offline recovery. |

Encrypted modes use HKDF to derive keys separately from the identification keys. Both encryption choices use 256-bit symmetric keys with substantial resistance to known quantum key-search attacks. The offline recovery record at `repo/recovery-v1` uses an HPKE envelope with ML-KEM-1024, HKDF-SHA-256 and AES-256-GCM. The saved fingerprint binds the offline identity to the original repository. The format is versioned and has an independent read fixture.

Starting with v0.1.53, a new AES or unencrypted repository authenticates its encryption choice in the recovery envelope. Older AES and unencrypted repositories remain readable. Offline recovery of an older repository requires at least one authenticated committed snapshot to distinguish these two modes; retain the local vault binding for an older empty repository. A newly initialized AES or unencrypted repository requires v0.1.53 or newer, including after a desktop rollback.

Choose the cipher before initializing a new repository. CLI users can run `sovrel config encryption xchacha20-poly1305` before `init`. The legacy `encryption: on` value means AES-256-GCM. To use a different mode, start another repository in an empty location or S3 prefix. Keep the existing location and recovery kit for the older snapshots.

The local secret opens the vault used for routine operation. With `secret_mode: phrase`, Argon2id derives an unlock key from a phrase of at least 24 characters for new repositories. A separate immutable record under `repo/phrase-recovery-v1` wraps the same random repository master key with Argon2id (3 passes, 64 MiB, 4 lanes, a fresh 16-byte salt) and AES-256-GCM. It binds the key to the original repository header and encryption mode. The phrase and destination are enough to recover on another computer; the local vault is not needed. Keep the phrase strong, unique and private: anyone who obtains the repository can try guesses offline. A human-chosen phrase does not automatically provide 256 bits of strength or a post-quantum security guarantee. The offline private key and fingerprint remain an independent recovery option.

Existing phrase-based repositories remain readable. Run `sovrel recovery enable-phrase` once while the original local vault and phrase are available; the next backup also attempts enrollment and reports a warning if it fails. Enrollment does not rewrite snapshots or the original recovery record. Until enrollment succeeds, an older repository still requires its original kit when the local vault is lost. Repositories using a generated binary secret have no user phrase and continue to require their kit for offline recovery.

## Verification and retention

A backup reads back newly uploaded objects before committing the snapshot. `verify` checks metadata and backup data due in the rolling verification window. `verify --full` reads and authenticates all stored backup data, using download bandwidth for remote repositories. An ordinary backup and a scheduled check have separate results.

The verifier keeps a locally authenticated record of observed snapshots. Retention writes an authenticated expiration receipt to the repository. These records can detect the unexplained loss of a known generation and block pruning. On a new machine the verifier checks the available repository. Keep verification history separately if you need to detect the loss of entire previously observed generations after a machine is replaced.

Preview with `sovrel prune --dry-run` before applying retention. `sovrel prune --apply` verifies before deleting and retains the most recent complete point until a newer complete point exists. An active backup, verification or CLI restore holds a repository lock to keep pruning from racing it. If a scheduled backup fails because another operation holds that lock, the next run is shown as a retry. Coordinate read-only desktop recovery with maintenance on the same repository. [Read the next backup time](desktop.md#read-the-next-backup-time)

## Backup and restore compatibility

**Before an upgrade**, record the ID of an older complete point and recover a file from it. Update every reader, including recovery media and maintenance agents, before creating large paged snapshots. After the upgrade, repeat the restore from the old point and from a new one. Check contents and the metadata your application relies on.

Large backups write authenticated version 2 manifest pages at 8,192 entries or roughly 8 MiB of estimated entry data. Snapshot listing reads the header. Version 1 backups remain readable. A rollback to a version 1 reader cannot recover version 2 snapshots.

- **Source consistency.** Direct reads are the default. For local Windows drive letters, select **Source consistency** in the schedule or run `sovrel agent schedule --source-snapshots vss`. Sovrel requests one transient native Volume Shadow Copy Service set across the job's drives. It uses no PowerShell. If capture is unavailable, `vss` warns and reads live files. Choose `vss-required` to fail instead. A writer failure detected during final verification blocks publication. The agent needs VSS privileges and sufficient shadow storage. Use live reads for network sources, macOS and Linux. Legacy `auto` warns and reads live files. Legacy `required` still stops the job. Set `off` to select direct reads explicitly.
- **Locked and unavailable sources.** Windows retries files and folders in use. By default, Sovrel saves the other entries when one stays locked. To stop on a persistent lock, turn off **Continue when a file or folder stays locked** in **Edit plan → Sources → Files in use**. The CLI equivalents are `sovrel config skip-locked-files off` for the plan and `sovrel backup --all --skip-locked-files=false` for one run. The transient Codex `.codex/.sqlite-maintenance.lock` is excluded and logged separately. A [second pass](#files-that-change-during-backup) gives changing files another chance. Files that remain unavailable or unstable are recorded as omissions. Other sources can still be saved when one folder is unavailable. The resulting point is **Partial** and the CLI returns exit code `3` for a saved partial backup. If every source is unavailable or the repository write cannot be validated, the affected backup fails.
- **Special files and links.** Runtime sockets, named pipes, and device nodes are excluded. Sovrel logs and excludes Windows directory junctions and mounted volumes inside a source, including compatibility aliases such as `My Music`. Add the real target separately to protect its files. Cloud files managed by a Windows sync provider are backed up when their data is present on disk. Online-only entries are listed as omissions.
- **Names and filesystem compatibility.** Unicode names and punctuation are preserved when the destination supports them. Sovrel maps names the destination cannot represent, including name collisions. It records those changes in the log and updates relative symbolic links to the restored paths. Linux names and link targets containing undecodable UTF-8 bytes are reported as omissions because the v1 format stores Unicode paths. If a link cannot be created, the other files are restored and the omission is reported as a partial restore. The CLI returns exit code `3` for a partial restore.
- **Metadata scope.** Standard restores include file contents, supported links, modes and timestamps. Unix numeric ownership requires sufficient privileges. Optional `extended_metadata: true` in the plan also captures Windows DACLs, Linux POSIX access and default ACLs and `user.*` attributes, or selected macOS attributes (Finder information, resource fork, tags, quarantine and `user.*`). Unix attributes are limited to 4 MiB per entry. A capture error keeps the content and marks the snapshot partial. Mac ACLs, Linux capabilities, security labels and DSM-specific ACLs are outside this scope.
- **Restoring access rules.** Only use `sovrel restore SNAPSHOT --to EMPTY_DIRECTORY --restore-metadata` with trusted archives on a compatible system. Restored Windows DACLs are protected against inheritance from the destination. Inherited source grants can become explicit grants. Review local account identifiers and access before sharing restored files. Failures applying saved attributes produce a partial result. Default recovery drills do not apply extended access rules.

On macOS, the system agent runs as root. The personal agent uses the desktop account. Keep their local destinations and credentials separate. If an earlier root-run agent left inaccessible files, pause it and have an administrator repair ownership on the affected repository prefix and plan cache. Re-enable the agent, verify the repository and restore a test file. On Linux, personal desktop plans use a per-user agent (`systemd --user`) and data under `~/.local/share/sovrel`. Servers use their configured system account and system service.

## Performance and caches

Backups upload and verify packs while scanning sources. Restore fetches packs ahead for large files and restores independent files concurrently. A large file can use up to eight pack readers, within the configured worker limit. Concurrent file restores share at most six additional prefetch slots. Repository index, manifest and pack checks run concurrently as well. Manifest reads are capped at two. Worker count defaults to four for backup, restore, verification, pruning, status and snapshot listing. Use `--workers N` or `SOVREL_WORKERS=N` to select 1–16 workers.

On local NTFS volumes, Sovrel can reuse unchanged content using the file ID and change time. During a live backup it rereads files open for writing. SMB sources and sources configured with `cautious: true` reread contents and deduplicate matching chunks. An unchanged backup should report `uploaded_content_bytes` near zero. `uploaded_metadata_bytes` includes the new snapshot, `read_bytes` measures source reads, and `downloaded_verification_bytes` measures verification downloads.

When comparing two runs, use the same job, storage destination and source contents. Separate cold and warm cache runs. A source reread can still result in full deduplication. Compare the [progress counters](cli.md#follow-a-backup) before tuning concurrency.

New manifests include authenticated pack hints for recovery without the local cache. Restore checks remote indexes and content and can scan remote indexes if hints are stale after compaction. Older snapshots can still use the local cache. The four most recently verified packs can be held in memory, up to 40 MiB of decompressed version 1 payload. Indexes, manifests and read buffers use additional memory. Pruning reuses verified metadata in a bounded 64 MiB cache.

## Append-only replica

Add a `replica` block alongside `repository` in the same private configuration. Use a separate bucket or endpoint for S3, or a separate repository location for local or SMB storage. The S3 replica role needs `GetObject` and `PutObject` on its own prefix. Exclude `DeleteObject` and `DeleteObjectVersion`. Sovrel sends `If-None-Match: *` with every replica write, checks the stored bytes and leaves replica objects in place. Enforce conditional writes with a provider-side policy so the identity cannot overwrite an existing object by omitting the header. [Amazon S3 conditional write enforcement](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes-enforce.html)

Run `sovrel replica verify --expect SNAPSHOT` to authenticate the replica's committed snapshots and packs using the local vault. The command works with the primary offline and only reads the replica. The expected snapshot ID is optional and lets you check for a specific recovery point. Use the offline identity and fingerprint to rehearse actual recovery.

Run `sovrel replica sync` before the first backup with a replica configured, including after a new `init`. It verifies the primary, copies existing objects and publishes commit markers last. You can repeat it after an interruption. At runtime the backup process needs access to the replica write credentials. Retention and locks affect the primary, so the replica can keep older generations. Plan the extra storage and provider-side retention accordingly. Test recovery using the replica as the `repository` and the original offline key and fingerprint.

### SFTP, WebDAV and cloud copies

Choose **Overview → Add a second copy → Cloud / SFTP** or use the commands below. These providers are available for a second copy and read-only recovery. Keep the primary on a local disk, SMB or S3. Allow space for a temporary repository object during upload. Every future backup must reach the replica to finish. Each object incurs a client invocation and read-back, so measure costs and time with a small plan first.

Install [rclone](https://rclone.org/docs/) in `/usr/bin`, `/usr/local/bin`, `/opt/homebrew/bin` or `Program Files/rclone`. A root agent needs a root-controlled installation. Use a private, dedicated directory outside the backup sources, accessible to the agent account. Create a separate configuration file with one remote named `sovrel`. Use the provider's normal authorization flow in `rclone config --config /private/sovrel.conf`. Protect the file as a secret (0600 on Unix). Give the client write access to this directory if token refresh requires it. Sovrel accepts these profile fields in addition to `type`.

| Provider | `type` | Profile settings |
| --- | --- | --- |
| [SFTP](https://rclone.org/sftp/) | `sftp` | `host`, `port`, `user`, `pass` or absolute `key_file`, optional `key_file_pass`, absolute `known_hosts_file`. Check the host fingerprint independently. Remote shell commands are disabled. |
| [WebDAV](https://rclone.org/webdav/) | `webdav` | HTTPS `url`, `vendor`, `user`, `pass`. For a private CA, select a trusted certificate or supply `--ca-file /private/ca.pem`. |
| [Google Drive](https://rclone.org/drive/) | `drive` | `token`, `scope`, `client_id`, `client_secret`, `root_folder_id`, `team_drive` |
| [OneDrive](https://rclone.org/onedrive/) | `onedrive` | `token`, `client_id`, `client_secret`, `drive_id`, `drive_type` |
| [Backblaze B2](https://rclone.org/b2/) | `b2` | `account` and `key`. Include the bucket name at the start of the prefix. |

Use one writer per dedicated prefix. Use letters, digits, underscores, dots and hyphens within folder names. Choose a new empty folder. The profile test checks read access. Adding a copy verifies the primary, synchronizes existing history and reads the objects back before saving the setting.

```sh
sovrel replica test-remote --provider sftp --profile /private/sovrel.conf --prefix laptop/history
sovrel replica add-remote --provider sftp --profile /private/sovrel.conf --prefix laptop/history
sovrel replica verify
sovrel --replica snapshots
sovrel --replica restore SNAPSHOT_ID --to /private/restore
```

Sovrel asks [rclone to skip existing files](https://rclone.org/docs/#immutable) and checks the returned contents. A mismatch fails the operation. This does not guarantee atomic creation across writers or provider-enforced immutability. Keep unrelated applications out of that prefix. No replica deletion or remote shell is required. If the original computer is unavailable, choose **Open backup → Cloud / SFTP**, reconnect the same provider and prefix, then supply the original recovery method. Keep the authorization details separate from the encrypted repository.

`bash tests/remote-copy.sh` uses ephemeral SFTP and TLS WebDAV servers on loopback. Google Drive, OneDrive and native B2 profile validation alone does not establish that a specific account can upload and recover data.

### Optional S3 Object Lock

Use a fresh replica bucket with Object Lock and versioning already enabled. Add the following keys inside `replica` alongside the bucket and separate credentials.

```yaml
replica:
  bucket: my-protected-copy
  region: eu-central-1
  object_lock_mode: governance
  object_lock_days: 30
```

The mode must be `governance` or `compliance` and the duration must be 1–36,500 days. Allow the replica identity to set and read object retention. Keep governance bypass rights separate. Check the [AWS Object Lock rules](https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-lock.html) before selecting compliance mode. It can prevent early removal even for administrators and incur storage costs.

Run `sovrel replica sync` after setting or changing the policy. Each new immutable write requires a checksum and confirmation of an actual version, matching mode and retention deadline. Previously written objects keep their original deadlines. A retry or sync can accept an existing version with matching bytes and active retention in the requested mode. An unprotected or expired existing object fails that check. Sovrel does not extend the retention of deduplicated objects automatically. Protect older shared packs and recovery headers for as long as dependent snapshots are needed. Do not configure this on the primary.

## Files that change during backup

Starting with 0.2.3, both scheduled and manual file backups automatically retry a live file once if Sovrel detects a change, replacement or disappearance while opening or reading it. No configuration change is needed.

Sovrel scans the remaining files in that source folder first. It waits up to 200 milliseconds for the whole batch, checks the paths and protected file identities again, then reads each retry from the beginning with fresh metadata. The queue holds names only and has an 8 MiB budget per source. Excess candidates are reported as omissions. Exclusions, source markers, persistent lock preferences and frozen Windows snapshots keep their existing behavior.

For example, the log can show the following messages.

```text
Retrying changed files in "www" (7 queued).
Recovered 6 of 7 files on retry in "www".
```

Open the omissions list to identify any remaining file. A successful retry contributes one entry, using the stable version read during the second pass. A missing or still-changing file is omitted once and the restore point stays partial. The logical size excludes discarded reads, though actual read and transfer counters can include that work. A live folder can contain versions from different times. Use database exports for running databases.
