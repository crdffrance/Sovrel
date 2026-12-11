# Native desktop screenshots

The PNG files in this directory are rendered by Sovrel's Fyne desktop interface with disposable sample data. They are documentation illustrations, not recordings of a backup account or evidence of an operating-system integration test. The sample host, paths, timestamps and snapshot IDs are fictional; no credentials are used.

From the repository root, regenerate them with:

```sh
SOVREL_SCREENSHOT_DIR="$PWD/docs/screenshots" go test -tags docscreenshot ./cmd/sovrel-gui -run '^TestDocumentationScreenshots$' -count=1
```

The tagged [screenshot test](../../cmd/sovrel-gui/docscreenshot_test.go) uses Fyne's software test renderer, so it does not need a display server. Review all images after changing the GUI. A screenshot cannot replace an interactive install, backup, restore or notification test on each operating system.

Set `SOVREL_SCREENSHOT_DARK=1` and use a separate output directory to preview the dark appearance without replacing the light images. Its `overview.png` is the source for `overview-dark.png`. Set `SOVREL_SCREENSHOT_COMPACT=1` to render at 800 × 600 for layout checks.
