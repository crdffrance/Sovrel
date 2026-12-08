//go:build darwin || windows

package main

import _ "embed"

//go:embed frontend/icon.png
var iconPNG []byte

func appIcon() []byte { return iconPNG }
