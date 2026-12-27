# Your first backup and restore

[Documentation](README.md) · [Download](../README.md#download) · [Desktop](#using-the-desktop-app) · [Terminal](#using-the-cli) · [Troubleshooting](troubleshooting.md)

For a first test, save two versions of a small text file. Recover the first version without replacing the second. This checks whether you can find an older point and open the file you actually need.

> [!IMPORTANT]
> If you already have backups, skip setup. Open **Restore → Open backup…** or follow [recovery from another machine](cli.md#recover-from-another-machine). Use the exact storage location and recovery method that created those backups.

## Before you start

- Choose a small source folder and a **separate destination**. Keep the repository outside all source folders. Use an empty folder or a dedicated S3 prefix for a new plan.
- Create a file called `hello.txt` in the source folder. Put the words `first version` inside. Choose a third location for recovered files.
- Keep the destination address, access information and recovery method available away from this device. A copy on the same drive can be lost with it.

| Destination | Have ready |
| --- | --- |
| Local disk | A writable directory on a separate volume. Check that the volume will be mounted at scheduled backup time. |
| S3 | Bucket, region, dedicated prefix, credentials and the HTTPS endpoint for a compatible provider. [Access requirements](cli.md#configure-s3-and-sources) |
| SMB on Windows or macOS | Share such as `//nas/backups`, optional subfolder and an account with access. [SMB requirements](repositories.md#storage-and-access) |

## Using the desktop app

1. Open **Plans → New plan**. Name the plan and select the source folder. Enter the destination and choose **Test destination**.
2. Select encryption and a schedule. For a new encrypted plan, store the exact phrase of at least 24 characters in a safe place. If you choose a recovery kit, keep `private.json` and `fingerprint.txt` together offline. With file encryption **Off**, the data is readable at the destination and the kit is required for recovery on another machine.
3. Create the plan and select **Back up now**. Wait for a complete point. If anything was omitted, check [partial backup](troubleshooting.md#partial-backup) before continuing.
4. Change the contents of `hello.txt` to `second version`. Run **Back up now** again. Wait for the second point.
5. In **Restore**, select the **earlier** point for this source. Click **Explore…**, select `hello.txt` and choose **Save a copy…**. Save it outside the source folder.

| Choose a version | Save the recovered file |
| --- | --- |
| ![Restore points with date and file browser](screenshots/restore.png) | ![Save a copy with point ID, destination and filename](screenshots/save-copy.png) |

Open both files. The restored copy should say `first version` and the working file should still say `second version`. To check access after losing the device, run [Test my restore](desktop.md#test-a-restore) with the phrase or kit.

## Using the CLI

Use this route on a machine with a [configured repository](cli.md#install-on-debian). Run as the plan owner. On a standard Debian system installation, prefix the Sovrel commands with `sudo`. Use the same profile throughout.

The examples assume a new job called `photos` and a source folder `/srv/photos` containing `hello.txt`. Replace those names and paths as needed. The first command previews the source. The second saves it in the plan for future runs.

```sh
sovrel backup files --path /srv/photos --dry-run
sovrel backup files --path /srv/photos --name photos
sovrel restore list
```

Record the **full snapshot ID** of the first `photos` point. Change the test file to `second version`, then run the saved job again.

```sh
sovrel backup photos
sovrel restore list
sovrel restore browse latest --job photos --recursive
```

Look under **ARCHIVE PATH**. A file can appear as `photos/hello.txt` even though its original path was `/srv/photos/hello.txt`. For a large tree, [browse one folder at a time](cli.md#browse-and-restore-a-folder).

Create a private output directory. Replace `FULL_ID` with the first ID you saved. Use the exact path shown in that point.

```sh
out=$(mktemp -d)
sovrel restore browse FULL_ID --recursive
sovrel restore FULL_ID --path photos/hello.txt --save-as "$out/first.txt"
sovrel restore files --name photos --path "$out/current" --latest
cat "$out/first.txt"
cmp /srv/photos/hello.txt "$out/current/photos/hello.txt" && echo "Latest copy matches"
```

Expect `first version` from the older copy and `Latest copy matches` from the comparison. If you restored as root, run the file checks under the same account. Keep the recovered files until you have checked them. The `photos` source remains in the plan.

## Before you rely on the schedule

| Check | Desktop | CLI |
| --- | --- | --- |
| Will the plan run? | Check **Next backup** and **Edit plan → Schedule**. | `sovrel agent status` |
| Did the scheduled run publish a point? | After the due time, check **Activity** and **Restore** for each source. | `sovrel restore list` |
| Can data be read back? | Choose **Plans → Integrity → Test my restore** and select the recovery method. | `sovrel verify --restore-test` checks a sample. For a [full drill](cli.md#full-restore-drills), allow temporary space for the largest job. |

On macOS, desktop plans run under the signed-in user. The separate system agent has its own profile. [Check which account owns your plan](cli.md#system-and-personal-plans).

For a server fleet, [pair an agent](agent-console.md#pair-an-installed-agent) after completing the local test. For a database job, also [test the SQL import](cli.md#test-a-sql-restore).
