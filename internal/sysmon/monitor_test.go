package sysmon

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/kanef1/mediahub/internal/domain"
)

func TestValidateDiskQuota(t *testing.T) {
	const gb = 1024 * 1024 * 1024

	// 25 GB свободно, 10 GB резерв, нужен файл 15 GB -> ровно хватает.
	if err := ValidateDiskQuota(25*gb, 10, 15*gb); err != nil {
		t.Fatalf("expected quota check to pass, got: %v", err)
	}

	// 20 GB свободно, 10 GB резерв, нужен файл 11 GB -> отказ.
	err := ValidateDiskQuota(20*gb, 10, 11*gb)
	if !errors.Is(err, domain.ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace, got: %v", err)
	}

	// Свободно меньше резерва -> отказ даже при файле 1 байт.
	err = ValidateDiskQuota(5*gb, 10, 1)
	if !errors.Is(err, domain.ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace when below reserve, got: %v", err)
	}
}

func TestMonitor_SnapshotAndDiskStats(t *testing.T) {
	mon := NewMonitor(t.TempDir(), 1)
	snap, err := mon.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	if snap.Disk.TotalBytes == 0 {
		t.Fatalf("expected non-zero TotalBytes for temp dir")
	}
	if snap.CollectedAt.IsZero() {
		t.Fatalf("expected non-zero CollectedAt")
	}
}

func TestParseProcMeminfo(t *testing.T) {
	raw := `MemTotal:        2048000 kB
MemFree:          200000 kB
MemAvailable:    1024000 kB
Buffers:           50000 kB
Cached:           500000 kB
`
	mem, err := parseProcMeminfo(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parseProcMeminfo failed: %v", err)
	}
	if !mem.Supported {
		t.Fatal("expected Supported=true")
	}
	if mem.TotalBytes != 2048000*1024 || mem.AvailableBytes != 1024000*1024 {
		t.Fatalf("unexpected memory bytes: %+v", mem)
	}
	if math.Abs(mem.UsedPercent-50.0) > 0.01 {
		t.Fatalf("expected ~50%% used, got %.2f", mem.UsedPercent)
	}
}

func TestParseProcLoadavg(t *testing.T) {
	l1, l5, l15, err := parseProcLoadavg(strings.NewReader("0.42 0.35 0.28 1/120 4567\n"))
	if err != nil {
		t.Fatalf("parseProcLoadavg failed: %v", err)
	}
	if l1 != 0.42 || l5 != 0.35 || l15 != 0.28 {
		t.Fatalf("unexpected loadavg values: %v %v %v", l1, l5, l15)
	}
}

func TestParseProcStatCPU(t *testing.T) {
	t1, err := parseProcStatCPU(strings.NewReader("cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0 0 0\n"))
	if err != nil {
		t.Fatalf("parseProcStatCPU t1 failed: %v", err)
	}
	t2, err := parseProcStatCPU(strings.NewReader("cpu  150 0 100 950 0 0 0 0 0 0\n"))
	if err != nil {
		t.Fatalf("parseProcStatCPU t2 failed: %v", err)
	}

	// delta total = 200, delta idle = 100 => 50% CPU
	usage := computeCPUUsagePercent(t1, t2)
	if math.Abs(usage-50.0) > 0.01 {
		t.Fatalf("expected 50%% CPU usage, got %.2f", usage)
	}
}
