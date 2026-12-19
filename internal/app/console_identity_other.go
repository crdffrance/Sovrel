//go:build !linux

package app

import "os"

func directoryIdentity(path string, info os.FileInfo, _ string) (string, error) {
	return treeIdentity(path, info)
}

func sameSourceDirectory(_ string, original, current os.FileInfo, _ string) bool {
	return os.SameFile(original, current)
}

func checkTreeEntry(anchor allowedTree, path string, info os.FileInfo) bool {
	return sameTree(anchor.ID, path, info) && (!info.IsDir() || sameMount(anchor.Path, path))
}
