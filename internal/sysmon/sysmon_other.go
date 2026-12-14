//go:build !linux

package sysmon

import "context"

func readMemoryStats() (MemoryStats, error) {
	return MemoryStats{Supported: false}, nil
}

func readCPUStats(_ context.Context) (CPUStats, error) {
	return CPUStats{Supported: false}, nil
}
