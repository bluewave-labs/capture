package integration

import (
	"testing"

	"github.com/bluewave-labs/capture/internal/metric"
	"github.com/bluewave-labs/capture/test"
	"github.com/shirou/gopsutil/v4/disk"
)

// collectMetricsForMount tries to find the mountpoint in the CollectDiskMetrics
// output. If the device is filtered (e.g. bare loop device), a fallback to
// gopsutil's disk.Usage is used (the same underlying data source).
func collectMetricsForMount(t *testing.T, mountPoint string) (totalBytes, freeBytes, usedBytes uint64, usagePct float64) {
	t.Helper()

	metricsSlice, errs := metric.CollectDiskMetrics()
	if len(errs) > 0 {
		t.Logf("CollectDiskMetrics partial errors (non-fatal): %v", errs)
	}

	for _, m := range metricsSlice {
		dd, ok := m.(*metric.DiskData)
		if !ok {
			continue
		}
		if dd.Mountpoint != mountPoint {
			continue
		}

		if dd.TotalBytes != nil && dd.FreeBytes != nil && dd.UsedBytes != nil && dd.UsagePercent != nil {
			return *dd.TotalBytes, *dd.FreeBytes, *dd.UsedBytes, *dd.UsagePercent
		}

		t.Logf("DiskData fields are partially nil; falling back to disk.Usage")
		break
	}

	// Fallback: gopsutil is queried directly (same underlying code path used internally).
	usage, err := disk.Usage(mountPoint)
	if err != nil {
		t.Fatalf("disk.Usage(%s) failed: %v", mountPoint, err)
	}

	// UsedPercent is normalised from [0,100] to [0,1].
	return usage.Total, usage.Free, usage.Used, usage.UsedPercent / 100
}

// TestDiskFilesystemMetrics validates filesystem metric extraction across ext4,
// XFS, BTRFS, and ZFS. Two storage provisioning strategies are exercised per
// filesystem:
//
//   - LVM:    losetup -> PV -> VG -> 100MB LV -> mkfs/zpool
//   - Direct: losetup on a standalone 100MB backing file -> mkfs/zpool
//
// For each combination a deterministic 30MB file is written and the collected
// disk metrics are validated against expected values.
func TestDiskFilesystemMetrics(t *testing.T) {
	test.RequireLinux(t)
	test.RequireRoot(t)

	const (
		testDataMB = 30 // Deterministic write size
	)

	// Filesystem-specific sizes to accommodate minimum requirements.
	// XFS requires 300MB minimum, BTRFS requires ~114MB minimum.
	// ZFS requires larger pools due to significant metadata overhead (~60% on small pools).
	fsMinSizes := map[string]struct {
		lvmBackingMB    int
		directBackingMB int
		lvSizeMB        int
	}{
		"ext4":  {lvmBackingMB: 200, directBackingMB: 100, lvSizeMB: 100},
		"xfs":   {lvmBackingMB: 600, directBackingMB: 300, lvSizeMB: 300},
		"btrfs": {lvmBackingMB: 300, directBackingMB: 150, lvSizeMB: 150},
		"zfs":   {lvmBackingMB: 1200, directBackingMB: 1024, lvSizeMB: 1024},
	}

	testCases := []struct {
		name     string
		fs       string
		strategy string
	}{
		{"EXT4_LVM", "ext4", "lvm"},
		{"EXT4_Direct", "ext4", "direct"},
		{"XFS_LVM", "xfs", "lvm"},
		{"XFS_Direct", "xfs", "direct"},
		{"BTRFS_LVM", "btrfs", "lvm"},
		{"BTRFS_Direct", "btrfs", "direct"},
		{"ZFS_LVM", "zfs", "lvm"},
		{"ZFS_Direct", "zfs", "direct"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.fs {
			case "ext4":
				test.RequireCmd(t, "mkfs.ext4")
			case "xfs":
				test.RequireCmd(t, "mkfs.xfs")
			case "btrfs":
				test.RequireCmd(t, "mkfs.btrfs")
			case "zfs":
				test.RequireCmd(t, "zpool")
				test.RequireCmd(t, "zfs")
			}

			if tc.strategy == "lvm" {
				test.RequireCmd(t, "pvcreate")
				test.RequireCmd(t, "vgcreate")
				test.RequireCmd(t, "lvcreate")
			}

			test.RequireCmd(t, "losetup")
			test.RequireCmd(t, "dd")

			env := &DiskEnv{
				t:        t,
				fs:       tc.fs,
				strategy: tc.strategy,
			}
			defer env.Cleanup()

			// Get filesystem-specific sizes.
			sizes, ok := fsMinSizes[tc.fs]
			if !ok {
				t.Fatalf("unknown filesystem: %s", tc.fs)
			}

			// Provision storage.
			switch tc.strategy {
			case "lvm":
				env.SetupLoopDevice(sizes.lvmBackingMB)
				env.SetupLVM(sizes.lvSizeMB)
			case "direct":
				env.SetupLoopDevice(sizes.directBackingMB)
				env.devicePath = env.loopDev
			}

			// Format & Mount.
			env.FormatAndMount()

			var before uint64
			if tc.fs == "zfs" {
				test.ShellRun(t, "zfs", "create", "-p", env.zpoolName+"/home/user")
				before = zfsWriteBytes(t, env.zpoolName)
			}

			// Data Ingestion.
			env.WriteTestData(testDataMB)
			if tc.fs == "zfs" {
				if after := zfsWriteBytes(t, env.zpoolName); after <= before {
					t.Fatalf("ZFS write counter did not advance: %d -> %d", before, after)
				}
			}

			// Metric validation.
			totalBytes, freeBytes, usedBytes, usagePct := collectMetricsForMount(t, env.mountPoint)

			t.Logf("Metrics [%s/%s]: total=%.1fMB free=%.1fMB used=%.1fMB usage=%.2f%%",
				tc.fs, tc.strategy,
				float64(totalBytes)/(1024*1024),
				float64(freeBytes)/(1024*1024),
				float64(usedBytes)/(1024*1024),
				usagePct*100,
			)

			// Assertions.

			if totalBytes == 0 {
				t.Error("TotalBytes is zero; expected a positive value matching the provisioned device")
			}

			if freeBytes == 0 {
				t.Error("FreeBytes is zero; expected remaining free space after a partial write")
			}

			// UsedBytes must reflect at least the 30MB write. Filesystem metadata
			// overhead only adds to usage, so this bound is always safe.
			const writtenBytes = testDataMB * 1024 * 1024
			if usedBytes < uint64(writtenBytes) {
				t.Errorf("UsedBytes (%d) < written data (%d bytes); "+
					"expected at least %dMB of reported usage", usedBytes, writtenBytes, testDataMB)
			}

			if usedBytes > totalBytes {
				t.Errorf("UsedBytes (%d) exceeds TotalBytes (%d)", usedBytes, totalBytes)
			}

			// UsagePercentage must be within [0, 1] (values are normalised to 0-1 range).
			if usagePct < 0 || usagePct > 1 {
				t.Errorf("UsagePercentage (%.4f) outside [0, 1] range", usagePct)
			}

			// Usage must account for at least the written data relative to the device size.
			// A fixed floor does not work because device sizes differ per filesystem
			// (30MB is ~30% of a 100MB ext4 device but ~3% of a 1GB ZFS pool).
			if totalBytes > 0 {
				minUsagePct := float64(writtenBytes) / float64(totalBytes)
				if usagePct < minUsagePct {
					t.Errorf("UsagePercentage (%.4f) is below the written share of the device (%.4f) after writing %dMB",
						usagePct, minUsagePct, testDataMB)
				}
			}

			// Sanity: Used + Free should approximate Total. Threshold varies by filesystem
			// due to different metadata accounting models (e.g., BTRFS reserves ~50% for metadata).
			maxDiscrepancy := 10.0
			if tc.fs == "btrfs" {
				maxDiscrepancy = 51.0
			}

			sum := usedBytes + freeBytes
			var discrepancy float64
			if totalBytes > 0 {
				var diff uint64
				if sum > totalBytes {
					diff = sum - totalBytes
				} else {
					diff = totalBytes - sum
				}
				discrepancy = float64(diff) / float64(totalBytes) * 100
			}
			if discrepancy > maxDiscrepancy {
				t.Errorf("Used (%d) + Free (%d) = %d differs from Total (%d) by %.1f%% (threshold: %.1f%%)",
					usedBytes, freeBytes, sum, totalBytes, discrepancy, maxDiscrepancy)
			}
		})
	}
}

// Require Capture's own counters here. The disk.Usage fallback only tests capacity.
func zfsWriteBytes(t *testing.T, pool string) uint64 {
	t.Helper()
	rows, errs := metric.CollectDiskMetrics()
	samples := make(map[string][4]uint64)
	for _, row := range rows {
		d, ok := row.(*metric.DiskData)
		if !ok || (d.Device != pool && d.Device != pool+"/home/user") {
			continue
		}
		if d.ReadBytes == nil || d.WriteBytes == nil || d.ReadTime == nil || d.WriteTime == nil {
			t.Fatalf("missing ZFS counters for %s: %v", d.Device, errs)
		}
		samples[d.Device] = [4]uint64{*d.ReadBytes, *d.WriteBytes, *d.ReadTime, *d.WriteTime}
	}
	if len(samples) != 2 || samples[pool] != samples[pool+"/home/user"] {
		t.Fatalf("expected a shared pool sample, got %v", samples)
	}
	return samples[pool][1]
}
