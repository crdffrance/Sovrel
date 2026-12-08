package main

import _ "embed"

//go:embed icon.png
var iconPNG []byte

func appIcon() []byte { return iconPNG }
