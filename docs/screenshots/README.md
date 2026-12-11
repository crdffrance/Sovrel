# Sovrel desktop gallery

[README](../../README.md) · [CLI operations](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md) · [Tests](https://github.com/crdffrance/Sovrel/blob/main/docs/testing.md)

These images come from Sovrel's Fyne desktop renderer. The host, paths, timestamps and restore points are sample data.

| Plans | Restore |
| --- | --- |
| ![Plans with destinations, next runs and integrity checks](overview.png) | ![Dated restore points and a searchable file tree](restore.png) |
| **Backup in progress** | **Activity** |
| ![Backup progress with rate and estimated time](backup-progress.png) | ![Recent operations and their results](activity.png) |
| **Create a plan** | **Schedule** |
| ![Plan setup wizard](setup.png) | ![Per-plan backup and maintenance schedule](schedule.png) |
| **Sources** | **Settings** |
| ![Folder and database configuration](sources.png) | ![Desktop update settings](maintenance.png) |
| **Dark appearance** | **About Sovrel** |
| ![Plans view in dark appearance](overview-dark.png) | ![About dialog with version and project site](about.png) |

## Regenerate the images

From the repository root, render a set of light screenshots and the active tray badge into a review directory.

```sh
output=$(mktemp -d)
SOVREL_SCREENSHOT_DIR="$output" go test -mod=readonly -tags docscreenshot ./cmd/sovrel-gui -run '^TestDocumentationScreenshots$' -count=1
```

Compare the new images with this gallery and copy the updated files after review. The renderer uses Fyne's software test driver and the same tray artwork as the app. [Screenshot source](https://github.com/crdffrance/Sovrel/blob/main/cmd/sovrel-gui/docscreenshot_test.go)

Use a separate output directory and set `SOVREL_SCREENSHOT_DARK=1` to render dark mode. Its `overview.png` is the source for `overview-dark.png`. Set `SOVREL_SCREENSHOT_COMPACT=1` to render at 800 × 600 for layout checks.
