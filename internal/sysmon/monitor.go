package sysmon

import (
	"context"
	"fmt"
	"syscall"
	"time"

	"github.com/kanef1/mediahub/internal/domain"
)

const bytesPerGB uint64 = 1024 * 1024 * 1024

// DiskStats описывает использование дискового пространства для раздела.
type DiskStats struct {
	Path           string
	TotalBytes     uint64
	FreeBytes      uint64
	AvailableBytes uint64
	UsedBytes      uint64
}

// MemoryStats описывает состояние оперативной памяти хоста/контейнера.
type MemoryStats struct {
	Supported      bool
	TotalBytes     uint64
	AvailableBytes uint64
	UsedBytes      uint64
	UsedPercent    float64
}

// CPUStats описывает нагрузку CPU и load average.
type CPUStats struct {
	Supported    bool
	UsagePercent float64
	Load1        float64
	Load5        float64
	Load15       float64
}

// Snapshot содержит единый срез системных метрик для команды /status.
type Snapshot struct {
	CPU         CPUStats
	Memory      MemoryStats
	Disk        DiskStats
	CollectedAt time.Time
}

// Monitor собирает системные метрики и контролирует неснижаемый остаток на диске.
type Monitor struct {
	mediaRoot     string
	minFreeDiskGB uint64
}

// NewMonitor создаёт Monitor для директории mediaRoot и минимального резерва minFreeDiskGB.
func NewMonitor(mediaRoot string, minFreeDiskGB uint64) *Monitor {
	return &Monitor{
		mediaRoot:     mediaRoot,
		minFreeDiskGB: minFreeDiskGB,
	}
}

// Snapshot собирает текущие метрики CPU, RAM и диска.
func (m *Monitor) Snapshot(ctx context.Context) (Snapshot, error) {
	disk, err := m.DiskStats()
	if err != nil {
		return Snapshot{}, fmt.Errorf("read disk stats: %w", err)
	}

	mem, err := readMemoryStats()
	if err != nil {
		return Snapshot{}, fmt.Errorf("read memory stats: %w", err)
	}

	cpu, err := readCPUStats(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read cpu stats: %w", err)
	}

	return Snapshot{
		CPU:         cpu,
		Memory:      mem,
		Disk:        disk,
		CollectedAt: time.Now(),
	}, nil
}

// DiskStats возвращает статистику свободного и занятого места для mediaRoot.
func (m *Monitor) DiskStats() (DiskStats, error) {
	return readDiskStats(m.mediaRoot)
}

// CheckDiskSpace проверяет правило: free_space - MIN_FREE_DISK_GB >= requiredBytes.
func (m *Monitor) CheckDiskSpace(requiredBytes int64) (DiskStats, error) {
	if requiredBytes < 0 {
		return DiskStats{}, fmt.Errorf("required bytes must be non-negative, got %d", requiredBytes)
	}

	stats, err := m.DiskStats()
	if err != nil {
		return DiskStats{}, err
	}

	if err := ValidateDiskQuota(stats.AvailableBytes, m.minFreeDiskGB, uint64(requiredBytes)); err != nil {
		return stats, err
	}
	return stats, nil
}

// ValidateDiskQuota проверяет, достаточно ли availableBytes с учётом резерва minFreeGB и размера файла.
func ValidateDiskQuota(availableBytes uint64, minFreeGB uint64, requiredBytes uint64) error {
	reserveBytes := minFreeGB * bytesPerGB
	if availableBytes < reserveBytes || availableBytes-reserveBytes < requiredBytes {
		return fmt.Errorf(
			"%w: available=%d bytes, reserve=%d bytes, required=%d bytes",
			domain.ErrInsufficientDiskSpace,
			availableBytes,
			reserveBytes,
			requiredBytes,
		)
	}
	return nil
}

func readDiskStats(path string) (DiskStats, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskStats{}, fmt.Errorf("statfs %q: %w", path, err)
	}

	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	avail := st.Bavail * bsize
	var used uint64
	if total >= free {
		used = total - free
	}

	return DiskStats{
		Path:           path,
		TotalBytes:     total,
		FreeBytes:      free,
		AvailableBytes: avail,
		UsedBytes:      used,
	}, nil
}
