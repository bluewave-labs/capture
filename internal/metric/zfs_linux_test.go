package metric

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
)

func fakeZpool(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if script != "" {
		// #nosec G306 -- this private test fixture must be executable.
		if err := os.WriteFile(filepath.Join(dir, "zpool"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestZFSCommandFailure(t *testing.T) {
	for name, script := range map[string]string{
		"unavailable": "",
		"denied":      "echo 'permission denied' >&2; exit 1",
		"hung":        "exec /bin/sleep 30",
	} {
		t.Run(name, func(t *testing.T) {
			p := disk.PartitionStat{Fstype: "zfs", Device: "tank/root/home", Mountpoint: fakeZpool(t, script)}
			start := time.Now()
			data, err := collectPartitionMetrics(p, make(zfsPoolStats))
			if elapsed := time.Since(start); elapsed > 5*time.Second || (name == "hung" && elapsed < 2*time.Second) {
				t.Fatalf("discovery took %v", elapsed)
			}
			if err.Error != "" || data == nil || data.Device != p.Device || data.TotalBytes == nil ||
				data.ReadBytes != nil || data.WriteBytes != nil || data.ReadTime != nil || data.WriteTime != nil {
				t.Fatalf("expected usage only, got %+v, %+v", data, err)
			}
		})
	}
}

func TestZFSPoolDiscovery(t *testing.T) {
	// Only stat a local block node. All counters and zpool output are fixtures.
	var device string
	for _, path := range []string{"/dev/loop0", "/dev/sda", "/dev/vda", "/dev/nvme0n1"} {
		if blockDeviceName(path) != "" {
			device = path
			break
		}
	}
	if device == "" {
		t.Skip("no visible block node")
	}
	dir := fakeZpool(t, `[ "$*" = "status -P tank" ] && [ "$LC_ALL" = C ] || exit 1
echo "  pool: tank
config:
    NAME STATE READ WRITE CKSUM
    tank ONLINE 0 0 0
      `+device+` ONLINE 0 0 0
errors: No known data errors"
`)
	t.Setenv("HOST_PROC", dir)
	row := fmt.Sprintf("8 0 %s 9 0 12 345 2 0 16 678 0 0 0\n", filepath.Base(device))
	if err := os.WriteFile(filepath.Join(dir, "diskstats"), []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	partition := disk.PartitionStat{Fstype: "zfs", Device: "tank/home/users", Mountpoint: dir}
	data, err := collectPartitionMetrics(partition, make(zfsPoolStats))
	if err.Error != "" || data == nil || data.Device != partition.Device || data.ReadBytes == nil || *data.ReadBytes != 12*512 {
		t.Fatalf("expected dataset with pool counters, got %+v, %+v", data, err)
	}
}

// Exercise the Linux sector and time conversions using gopsutil's proc override.
func TestZFSLinuxCounters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOST_PROC", dir)
	const diskstats = "8 1 sda1 9 0 12 345 2 0 16 678 0 0 0\n" +
		"8 17 sdb1 2 0 3 4 2 0 16 7 0 0 0\n"
	if err := os.WriteFile(filepath.Join(dir, "diskstats"), []byte(diskstats), 0600); err != nil {
		t.Fatal(err)
	}
	names := []string{"sda1", "sdb1"}
	stats, err := disk.IOCounters(names...)
	if err != nil {
		t.Fatal(err)
	}
	got := sumZFSIO("tank", names, stats)
	if got == nil || got.ReadBytes != 15*512 || got.WriteBytes != 32*512 || got.ReadTime != 349 || got.WriteTime != 685 {
		t.Fatalf("expected cumulative bytes and milliseconds, got %+v", got)
	}
}
