# System backups and offline recovery

[Documentation](README.md) · [First backup](getting-started.md) · [Troubleshooting](troubleshooting.md)

[Inventory](#inventory) · [Disk images](#disk-images-and-guests) · [Docker](#docker) · [Proxmox](#proxmox) · [Offline recovery](#offline-rescue-media)

Test experimental integrations in isolation before relying on them. Keep the original backup and a separate recovery method until a restore has been verified.

## Choose a job

Open **Edit plan → Sources → System backups** or add a job to an initialized test plan with the CLI. Configure only the jobs that match your host. Each runs with the plan’s normal backup schedule, uses the same repository and creates its own restore point. An export that fails cannot publish a successful restore point. Earlier points remain available according to retention.

| Job | Example | Recovery output |
| --- | --- | --- |
| Applications and schedule | `sovrel capture add software inventory` | `inventory.json` and `schedule.yaml` |
| Standalone offline image | `sovrel capture add workstation image /srv/offline/workstation.img` | `disk.img` with the original extension |
| Local Docker volume | `sovrel capture add site docker-volume site-data` | `volume.tar` |
| Local Proxmox VM on Linux, experimental | `sovrel capture add guest proxmox-vm 800` | `vzdump-qemu-800.vma.zst` |

For example, after adding the inventory job, run the commands below. Replace `FULL_ID` with the complete ID for **software**. Pick a fresh output directory.

```sh
sovrel capture list
sovrel backup software
sovrel verify --full
sovrel snapshots
sovrel restore FULL_ID --to /srv/recovered-inventory
sovrel template import /srv/recovered-inventory/schedule.yaml
```

The last command previews the changes. Review them before repeating with `--apply`. The template contains scheduling and transfer preferences. Credentials, sources, retention rules and destinations are excluded. Use `sovrel capture remove software` to remove the job. Existing restore points follow normal retention.

### Inventory

The inventory lists machine-wide uninstall entries on Windows, top-level application bundles in the two standard Applications folders on macOS, or packages from dpkg, rpm or apk on Linux. It may miss portable or per-user software. It records the OS, processor architecture and current time zone offset. It does not reinstall software or save license keys. Back up application data and configuration folders separately. Treat inventories as sensitive.

### Disk images and guests

Shut down the system that owns the image. Keep the file offline throughout the backup. Use one self-contained, exported image with a **.raw**, **.img**, **.vhdx**, **.vdi**, **.qcow2** or **.vma** extension. Flatten dependent images with the original platform’s tools first. Sovrel reads the selected file. It cannot determine whether a guest is running or a backing file is missing. It does not capture a running computer’s physical disk, firmware, TPM or external encryption keys.

After restoring, compare the image with a known digest and boot a working copy in an isolated compatible VM. Check the partitions, applications and data before considering a migration. Never attach a duplicate guest to a production network during testing.

### Docker

Use a local Linux Docker engine or a personal macOS plan. The account must have access to Docker and the trusted helper image `debian:bookworm-slim` must already be present. The job starts the helper with networking disabled and the source mounted read-only. Stop containers and other writers first. Sovrel checks for active containers before and after the archive, which cannot exclude all concurrent changes. Use database-specific backup jobs for live databases.

Inspect the recovered archive before extracting it into a new empty volume. Recreate container configuration, secrets and service connections separately. Start a test container against the restored volume. See [Docker volume backup and restore](https://docs.docker.com/engine/storage/volumes/) and [the disposable round trip](../tests/docker-integration.sh).

### Proxmox

The experimental adapter runs [vzdump](https://github.com/proxmox/pve-docs/blob/master/vzdump.adoc) locally in snapshot mode and streams Zstandard output. It requires the VM’s local configuration and permission to run the export. Confirm snapshot support and workload consistency with the hypervisor administrator. The stream check cannot establish application consistency or bootability. Validate the archive with Proxmox and restore to a fresh VM ID on a separate test host. The synthetic stream test does not qualify this integration for production.

## Offline rescue media

The experimental x86-64 UEFI image boots a small Linux environment for local recovery. It contains the CLI, no credentials and no network setup. It never mounts a data disk automatically. It is unsigned and has no Secure Boot support. No physical USB, Apple silicon, RAID or encrypted-device support has been validated. Use a test VM first.

Build locally with Go and a disposable Debian container. Only the packaging scripts and the new output folder are mounted. The build downloads Debian packages. Never run the container build script on your host.

```sh
out=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$out/sovrel" ./cmd/sovrel
docker run --rm -v "$PWD/packaging/rescue:/src:ro" -v "$out:/out" debian:bookworm-slim bash /src/build.sh
go build -o "$out/host-sovrel" ./cmd/sovrel
bash tests/rescue-roundtrip.sh "$out/host-sovrel" "$out/sovrel-rescue.img" /path/to/edk2-x86_64-code.fd /path/to/edk2-i386-vars.fd
```

The test uses Python 3 and QEMU. Supply a matching code and variables pair or one combined firmware file. It backs up the image, verifies it, restores it, compares every byte, then boots only the restored copy with temporary writes. The in-memory drill removes access to its original vault and uses an offline recovery key. Run `rescue-drill` from the rescue shell to repeat the drill.

For a second, independent test, keep the same build and firmware. Run the following with Docker and the Debian image available locally.

```sh
python3 tests/rescue-disks.py "$out/host-sovrel" "$out/sovrel-rescue.img" /path/to/edk2-x86_64-code.fd /path/to/edk2-i386-vars.fd
```

The test creates two encrypted restore points on the host. It presents a simulated USB disk and a separate kit disk as read-only devices. It boots without the original configuration, secret file or local vault. The assistant recovers the older version by phrase and the newer version by kit to a third writable disk. After shutdown the test reads both files from the ext4 image and checks the source image hashes.

### Guided recovery from the boot menu

Boot **CRDF Sovrel rescue** in the test VM. Run `blkid` and verify the source and output volumes before mounting anything. Mount the disconnected repository read-only at `/mnt/repo` and a separate writable filesystem at `/mnt/output`. On ext4, use `ro,noload,nodev,nosuid,noexec` on the source to avoid journal replay. Avoid running programs from either disk. If the source needs journal recovery, work with a separate copy.

Run `rescue-files` if the backup folder is `/mnt/repo/backup`. For `/mnt/repo/My backups` run `rescue-files "My backups"`. Use `rescue-files .` for the root of the mounted disk. The helper checks the mount modes and rejects overlapping filesystems. It never partitions or formats a disk. Its target is a new folder named `/mnt/output/recovered`.

Follow the [guided recovery steps](cli.md#guided-local-recovery). Check the keyboard layout before entering a secret. For the kit, use a protected copy in RAM and keep `private.json` private. After verifying the files, unmount both volumes and power off. If a folder already exists, choose another name with `sovrel rescue` or use the manual commands below to resume.

### Recover from a disconnected local repository

Use an isolated copy with no writers or cleanup running. The CLI’s **--read-only** option deliberately skips repository locking. It requires offline credentials and only supports listing and restoring from a local repository. Mount the repository read-only and use a separate writable disk with sufficient free space. On ext4, avoid journal replay on the source. Check the mounts before continuing. Paths in this example assume the repository is under `/mnt/repo/backup` and the output disk is mounted at `/mnt/output`.

```sh
umask 077
cat >/root/recovery.yaml <<'YAML'
host: rescue
repository: {local_path: /mnt/repo/backup}
cache_dir: /root/cache
backups: []
YAML
export SOVREL_CONFIG=/root/recovery.yaml
sovrel --read-only --identity /root/private.json --fingerprint FINGERPRINT snapshots
sovrel --read-only --identity /root/private.json --fingerprint FINGERPRINT restore FULL_ID --to /mnt/output/recovered
```

Supply the original trusted fingerprint and copy the kit’s private file to a protected location in RAM first. With phrase recovery, substitute `--phrase-file /root/phrase` for both identity flags. Keep the phrase off the command line. Check recovered files before unmounting both volumes. Shut down the environment to discard its temporary credentials. No command here writes an image over a physical disk.
