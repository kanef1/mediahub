package sysmon

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type cpuTimes struct {
	idle  uint64
	total uint64
}

// parseProcMeminfo парсит /proc/meminfo и вычисляет объём занятой памяти.
func parseProcMeminfo(r io.Reader) (MemoryStats, error) {
	var totalKB, availKB, freeKB, buffersKB, cachedKB uint64
	var hasTotal, hasAvail bool

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}

		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			totalKB = val
			hasTotal = true
		case "MemAvailable":
			availKB = val
			hasAvail = true
		case "MemFree":
			freeKB = val
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		}
	}
	if err := scanner.Err(); err != nil {
		return MemoryStats{}, fmt.Errorf("scan meminfo: %w", err)
	}
	if !hasTotal || totalKB == 0 {
		return MemoryStats{}, fmt.Errorf("MemTotal not found in /proc/meminfo")
	}

	if !hasAvail {
		availKB = freeKB + buffersKB + cachedKB
	}
	if availKB > totalKB {
		availKB = totalKB
	}

	totalBytes := totalKB * 1024
	availBytes := availKB * 1024
	usedBytes := totalBytes - availBytes
	usedPercent := float64(usedBytes) / float64(totalBytes) * 100

	return MemoryStats{
		Supported:      true,
		TotalBytes:     totalBytes,
		AvailableBytes: availBytes,
		UsedBytes:      usedBytes,
		UsedPercent:    usedPercent,
	}, nil
}

// parseProcLoadavg парсит первую тройку значений из /proc/loadavg.
func parseProcLoadavg(r io.Reader) (load1, load5, load15 float64, err error) {
	data, err := io.ReadAll(io.LimitReader(r, 1024))
	if err != nil {
		return 0, 0, 0, fmt.Errorf("read loadavg: %w", err)
	}

	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return 0, 0, 0, fmt.Errorf("unexpected loadavg format: %q", strings.TrimSpace(string(data)))
	}

	load1, err = strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load1: %w", err)
	}
	load5, err = strconv.ParseFloat(fields[1], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load5: %w", err)
	}
	load15, err = strconv.ParseFloat(fields[2], 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse load15: %w", err)
	}

	return load1, load5, load15, nil
}

// parseProcStatCPU парсит первую строку "cpu ..." из /proc/stat.
func parseProcStatCPU(r io.Reader) (cpuTimes, error) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return cpuTimes{}, fmt.Errorf("unexpected cpu line in /proc/stat: %q", line)
		}

		var total uint64
		var idle, iowait uint64
		for i, raw := range fields[1:] {
			val, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return cpuTimes{}, fmt.Errorf("parse cpu field %d: %w", i, err)
			}
			total += val
			if i == 3 {
				idle = val
			}
			if i == 4 {
				iowait = val
			}
		}

		return cpuTimes{
			idle:  idle + iowait,
			total: total,
		}, nil
	}

	if err := scanner.Err(); err != nil {
		return cpuTimes{}, fmt.Errorf("scan /proc/stat: %w", err)
	}
	return cpuTimes{}, fmt.Errorf("cpu line not found in /proc/stat")
}

func computeCPUUsagePercent(prev, curr cpuTimes) float64 {
	if curr.total <= prev.total {
		return 0
	}
	totalDelta := curr.total - prev.total
	var idleDelta uint64
	if curr.idle > prev.idle {
		idleDelta = curr.idle - prev.idle
	}
	if idleDelta >= totalDelta {
		return 0
	}
	return float64(totalDelta-idleDelta) / float64(totalDelta) * 100
}
