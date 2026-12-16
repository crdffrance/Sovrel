//go:build !windows

package main

import "net/url"

func (u *desktopUI) revealDirectory(dir string) error {
	return u.app.OpenURL(&url.URL{Scheme: "file", Path: dir})
}
