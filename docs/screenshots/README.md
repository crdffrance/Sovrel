# CRDF Sovrel gallery

[README](../../README.md) · [Desktop guide](../desktop.md) · [CLI operations](../cli.md) · [Tests](../testing.md)

## Sovrel Console

![Sovrel Console overview of sample devices and recent backups](console.png)

[Connect an agent](../agent-console.md) · [Guide de la console en français](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md)

## Desktop

These desktop views use sample hosts, paths and restore points.

| Plans | Restore |
| --- | --- |
| ![Plans with destinations, next runs and integrity checks](overview.png) | ![Dated restore points and a searchable file tree](restore.png) |
| **Backup in progress** | **Activity** |
| ![Backup progress with rate and estimated time](backup-progress.png) | ![Recent operations showing a red Needs attention result and the Copy logs button](activity.png) |
| **Create a plan** | **Schedule** |
| ![Plan setup wizard](setup.png) | ![Automatically saved per-plan backup and maintenance settings](schedule.png) |
| **Sources** | **Settings** |
| ![Folder and database configuration](sources.png) | ![Desktop update settings](maintenance.png) |
| **Backup calendar** | **Detailed plan** |
| ![Selected date and daily totals](calendar.png) | ![Advanced plan view](advanced.png) |
| **Dark appearance** | **About CRDF Sovrel** |
| ![Plans view in dark appearance](overview-dark.png) | ![About dialog with version and project site](about.png) |

## Testing recovery

[Choose a recovery method](../desktop.md#test-a-restore) and enter the required details to enable **Start test**. These compact windows use sample data.

| English | Français |
| --- | --- |
| ![Test my restore with an empty phrase field](check-restore.png) | ![Tester ma restauration avec une phrase secrète](check-restore-fr.png) |

## Recovery warnings

These French screenshots come from the Debian beta 6 test session with a disposable plan.

**Destination unavailable.** Reconnect the drive and refresh. The previously selected version is cleared until Sovrel can read the repository again.

![Restore message above the two columns after a failed refresh](restore-offline-fr.png)

**Incomplete backup.** Review the omitted files in Restore and run a new backup. The test checks the newest point even when an older complete one is available.

![Test my restore reporting the incomplete latest restore point](restore-partial-fr.png)

## Saving a copy

Check the date, plan and short point ID. Choose the destination and an optional new filename. A conflict creates a numbered copy.

![Save a copy dialog with version, folder and filename](save-copy.png)

[French backup progress](backup-progress-fr.png) · [Compact French restore view](restore-fr.png) · [French copy dialog](save-copy-fr.png) · [French schedule](schedule-fr.png)

## Restoring a folder

This capture comes from a recovery test on a Debian virtual display. The window reopened after a close request during the restore because no tray icon was available. Progress tracks bytes, so 84% of the data was already on disk even though more than half the files remained. After completion, all 8,003 files matched their original SHA-256 checksums.

![Linux restore at 84% with the data rate, time estimate and system tray notice](restore-linux.png)

## Regenerate the images

The renderer produces the sample views. To reproduce the live Linux capture, follow the [installed desktop checks](../testing.md#installed-linux-desktop).

From the repository root, render the light screenshots and the backup and attention tray badges into a review directory.

```sh
output=$(mktemp -d)
SOVREL_SCREENSHOT_DIR="$output" go test -mod=readonly -tags docscreenshot ./cmd/sovrel-gui -run '^TestDocumentationScreenshots$' -count=1
```

Compare the new images with this gallery and copy the updated files after review. The renderer uses Fyne's software test driver and the same tray artwork as the app. [Screenshot source](../../cmd/sovrel-gui/docscreenshot_test.go)

Set `SOVREL_SCREENSHOT_DRILL_ONLY=1` and `SOVREL_SCREENSHOT_COMPACT=1` to review just the compact overview and restore test. Use a separate output directory and set `SOVREL_SCREENSHOT_DARK=1` to render dark mode. Its `overview.png` is the source for `overview-dark.png`. Set `SOVREL_SCREENSHOT_COMPACT=1` to render at 800 × 600 for layout checks. Set `SOVREL_SCREENSHOT_LANGUAGE` to `en`, `fr`, `es`, `de`, `it`, `pt`, `nl`, `pl`, `sv` or `uk` to render another language.
