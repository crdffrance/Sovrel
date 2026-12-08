package durable

import "os"

// Windows does not permit flushing an open directory handle through os.File.Sync.
// Every caller has already flushed the newly written file before publication.
func SyncDirectory(_ *os.File) error { return nil }
