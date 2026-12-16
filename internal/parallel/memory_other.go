//go:build !windows && !darwin

package parallel

func platformMemory() uint64 { return 0 }
