//go:build linux

package sysmon

import (
	"context"
	"os"
	"time"
)

func readMemoryStats() (MemoryStats, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return MemoryStats{}, err
	}
	defer f.Close()

	return parseProcMeminfo(f)
}

func readCPUStats(ctx context.Context) (CPUStats, error) {
	l1, l5, l15, err := readLoadavg()
	if err != nil {
		return CPUStats{}, err
	}

	t1, err := readCPUTimes()
	if err != nil {
		return CPUStats{}, err
	}

	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return CPUStats{}, ctx.Err()
	case <-timer.C:
	}

	t2, err := readCPUTimes()
	if err != nil {
		return CPUStats{}, err
	}

	return CPUStats{
		Supported:    true,
		UsagePercent: computeCPUUsagePercent(t1, t2),
		Load1:        l1,
		Load5:        l5,
		Load15:       l15,
	}, nil
}

func readLoadavg() (float64, float64, float64, error) {
	f, err := os.Open("/proc/loadavg")
	if err != nil {
		return 0, 0, 0, err
	}
	defer f.Close()

	return parseProcLoadavg(f)
}

func readCPUTimes() (cpuTimes, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()

	return parseProcStatCPU(f)
}
