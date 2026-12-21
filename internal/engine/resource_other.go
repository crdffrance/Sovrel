//go:build !linux

package engine

import "time"

// No platform disk utilization counter available. Memory, CPU quota and
// observed batch latency still constrain parallel reads.
func (*resourceSample) sample(time.Time, string) (bool, int64) { return false, 0 }
