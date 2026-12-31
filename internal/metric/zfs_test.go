package metric

import (
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

func TestZFSLayouts(t *testing.T) {
	for _, group := range []string{"mirror-0", "raidz1-0", "raidz2-0", "raidz3-0", "draid1:2d:4c:1s-0"} {
		t.Run(group, func(t *testing.T) {
			rows := group + " ONLINE\n  /dev/a ONLINE\n  /dev/b ONLINE\n  /dev/c ONLINE\n  /dev/d ONLINE\n" +
				"mirror-1 ONLINE\n  /dev/e ONLINE\n  /dev/f ONLINE\n"
			got := zfsLeaves(rows, path.Base)
			if !slices.Equal(got, []string{"a", "b", "c", "d", "e", "f"}) {
				t.Fatalf("unexpected members %v", got)
			}
		})
	}
}

const mirrorStatus = `  pool: tank
 state: ONLINE
config:

        NAME                       STATE     READ WRITE CKSUM
        tank                       ONLINE       0     0     0
          mirror-0                 ONLINE       0     0     0
            /dev/disk/by-id/one    ONLINE       0     0     0
            /dev/disk/by-id/two    ONLINE       0     0     0

errors: No known data errors
`

func TestZFSDatasetSamples(t *testing.T) {
	pools := make(zfsPoolStats)
	var calls []string
	collect := func(name string) *disk.IOCountersStat {
		calls = append(calls, name)
		if name == "missing" {
			return nil
		}
		return &disk.IOCountersStat{Name: name, ReadBytes: 123}
	}
	nested := pools.forDataset("tank/ROOT/system", collect)
	if nested == nil || nested.Name != "tank" || pools.forDataset("tank", collect) != nested || pools.forDataset("tank@snap", collect) != nested {
		t.Fatal("datasets must share one pool sample")
	}
	for _, dataset := range []string{"missing/a", "missing/b", "", "/bad", "-v"} {
		if pools.forDataset(dataset, collect) != nil {
			t.Fatalf("unexpected sample for %q", dataset)
		}
	}
	if !slices.Equal(calls, []string{"tank", "missing"}) {
		t.Fatalf("collected %v", calls)
	}
}

func TestZFSMirror(t *testing.T) {
	devices := map[string]string{"/dev/disk/by-id/one": "sda1", "/dev/disk/by-id/two": "sdb1"}
	resolve := func(path string) string { return devices[path] }
	names := zfsMembers("tank", mirrorStatus, resolve)
	if !slices.Equal(names, []string{"sda1", "sdb1"}) {
		t.Fatalf("members = %v", names)
	}
	stats := map[string]disk.IOCountersStat{
		"sda1": {ReadBytes: 1 << 42, WriteBytes: 4096, ReadTime: 30, WriteTime: 40},
		"sdb1": {ReadBytes: 512, WriteBytes: 4096, ReadTime: 4, WriteTime: 5},
		"sda":  {ReadBytes: 999, WriteBytes: 999},
	}
	got := sumZFSIO("tank", names, stats)
	if got == nil || got.ReadBytes != (1<<42)+512 || got.WriteBytes != 8192 || got.ReadTime != 34 || got.WriteTime != 45 {
		t.Fatalf("unexpected physical counters: %+v", got)
	}
	devices["/dev/disk/by-id/two"] = "sda1"
	if sumZFSIO("tank", zfsMembers("tank", mirrorStatus, resolve), stats) != nil {
		t.Fatal("counted the same device twice via aliases")
	}
	delete(stats, "sdb1")
	if sumZFSIO("tank", names, stats) != nil || sumZFSIO("tank", nil, stats) != nil {
		t.Fatal("reported incomplete counters")
	}
}

func TestZFSReplacement(t *testing.T) {
	stats := map[string]disk.IOCountersStat{
		"one": {WriteBytes: 100}, "two": {WriteBytes: 200}, "new": {WriteBytes: 10},
	}
	sample := func(status string) *disk.IOCountersStat {
		return make(zfsPoolStats).forDataset("tank/home", func(pool string) *disk.IOCountersStat {
			return sumZFSIO(pool, zfsMembers(pool, status, path.Base), stats)
		})
	}
	if got := sample(mirrorStatus); got == nil || got.WriteBytes != 300 {
		t.Fatalf("initial mirror: %+v", got)
	}
	degraded := strings.ReplaceAll(mirrorStatus, "tank                       ONLINE", "tank                       DEGRADED")
	if got := sample(degraded); got != nil {
		t.Fatalf("degraded pool returned %+v", got)
	}
	replacing := strings.ReplaceAll(mirrorStatus, "/dev/disk/by-id/two", "replacing-1 ONLINE\n  /dev/disk/by-id/two ONLINE\n  /dev/disk/by-id/new")
	if got := sample(replacing); got != nil {
		t.Fatalf("replacement in progress returned %+v", got)
	}
	if got := sample(strings.ReplaceAll(mirrorStatus, "/dev/disk/by-id/two", "/dev/disk/by-id/new")); got == nil || got.WriteBytes != 110 {
		t.Fatalf("expected counters from the new members, got %+v", got)
	}
}

func TestZFSDeviceClasses(t *testing.T) {
	rows := `  /dev/nvme0n1p1 ONLINE
logs
  /dev/sda1 ONLINE
cache
  /dev/sdb1 ONLINE
spares
  /dev/sdc1 AVAIL
  /dev/sdd1 INUSE
  123456 UNAVAIL`
	got := zfsLeaves(rows, path.Base)
	if !slices.Equal(got, []string{"nvme0n1p1", "sda1", "sdb1"}) {
		t.Fatalf("active devices = %v", got)
	}
}

func TestZFSInvalidStatus(t *testing.T) {
	for name, status := range map[string]string{
		"rates":         "tank\t123\t456\t7\t8\t999\t888\n",
		"wrong pool":    strings.ReplaceAll(mirrorStatus, "tank", "other"),
		"bad header":    strings.ReplaceAll(mirrorStatus, "STATE", "OTHER"),
		"missing cache": strings.ReplaceAll(mirrorStatus, "\nerrors:", "\ncache\n  123456 UNAVAIL\nerrors:"),
		"offline":       strings.ReplaceAll(mirrorStatus, "two    ONLINE", "two    OFFLINE"),
		"missing link":  strings.ReplaceAll(mirrorStatus, "/dev/disk/by-id/two", "/dev/missing"),
		"file":          strings.ReplaceAll(mirrorStatus, "/dev/disk/by-id/two", "/tmp/sdb1"),
		"unknown":       strings.ReplaceAll(mirrorStatus, "mirror-0", "unknown-0"),
		"truncated":     strings.Split(mirrorStatus, "/dev/disk/by-id/two")[0],
		"missing leg":   strings.Split(mirrorStatus, "/dev/disk/by-id/two")[0] + "\nerrors: none",
	} {
		t.Run(name, func(t *testing.T) {
			names := zfsMembers("tank", status, func(path string) string {
				if path == "/dev/missing" {
					return ""
				}
				return path
			})
			if len(names) != 0 {
				t.Fatalf("accepted %v", names)
			}
		})
	}
}
