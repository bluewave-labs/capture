package metric

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
)

// Cache both successful and unavailable samples for one CollectDiskMetrics call.
type zfsPoolStats map[string]*disk.IOCountersStat

func (p zfsPoolStats) forDataset(dataset string, collect func(string) *disk.IOCountersStat) *disk.IOCountersStat {
	pool, _, _ := strings.Cut(dataset, "/")
	pool, _, _ = strings.Cut(pool, "@")
	if pool == "" || strings.HasPrefix(pool, "-") {
		return nil
	}
	if _, ok := p[pool]; !ok {
		p[pool] = collect(pool)
	}
	return p[pool]
}

// ZFS I/O is optional. Never substitute zpool iostat bandwidth for byte counters.
func collectZFSIOStats(pool string) *disk.IOCountersStat {
	if runtime.GOOS != "linux" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// #nosec G204 -- pool comes from the mount table and cannot be an option.
	cmd := exec.CommandContext(ctx, "zpool", "status", "-P", pool)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "ZFS_COLOR=0")
	output, err := cmd.Output()
	if err != nil {
		return nil
	}
	names := zfsMembers(pool, string(output), blockDeviceName)
	if len(names) == 0 {
		return nil
	}
	stats, err := disk.IOCounters(names...)
	if err != nil {
		return nil
	}
	return sumZFSIO(pool, names, stats)
}

func blockDeviceName(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Dir(resolved) != "/dev" {
		return ""
	}
	info, err := os.Stat(resolved)
	if err != nil || info.Mode().Type() != os.ModeDevice {
		return ""
	}
	return filepath.Base(resolved)
}

var zfsGroup = regexp.MustCompile(`^(mirror|raidz[123]|draid[123]:[0-9]+d:[0-9]+c:[0-9]+s)-[0-9]+$`)

// Parse only the config table. Require its terminator to avoid partial
// counters if the output ends in the middle of a group.
func zfsMembers(pool, status string, resolve func(string) string) []string {
	_, config, _ := strings.Cut(status, "\nconfig:")
	config, _, ok := strings.Cut(config, "\nerrors:")
	if !ok {
		return nil
	}
	header, config, _ := strings.Cut(strings.TrimSpace(config), "\n")
	root, rows, _ := strings.Cut(config, "\n")
	if !zfsRowMatches(header, "NAME", "STATE") || !zfsRowMatches(root, pool, "ONLINE") {
		return nil
	}
	return zfsLeaves(rows, resolve)
}

func zfsRowMatches(line, name, state string) bool {
	fields := strings.Fields(line)
	return len(fields) >= 2 && fields[0] == name && fields[1] == state
}

// Cache devices contribute physical I/O, so missing ones invalidate the sum.
// The spare inventory contributes nothing. Active replacements appear in the tree.
func zfsLeaves(rows string, resolve func(string) string) []string {
	var names []string
	classes := []string{"logs", "special", "dedup", "cache", "spares"}
	spares := false
	// Each mirror or parity group must supply at least two leaves.
	minLeaves := 0
	for line := range strings.SplitSeq(rows, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		switch {
		case spares:
			if len(fields) < 2 || !slices.Contains([]string{"AVAIL", "INUSE", "UNAVAIL"}, fields[1]) {
				return nil
			}
		case len(fields) == 1 && len(names) >= minLeaves && slices.Contains(classes, name):
			spares = name == "spares"
		case len(fields) < 2 || fields[1] != "ONLINE":
			return nil
		case strings.HasPrefix(name, "/dev/"):
			device := resolve(name)
			if device == "" {
				return nil
			}
			names = append(names, device)
		case len(names) >= minLeaves && zfsGroup.MatchString(name):
			minLeaves = len(names) + 2
		default:
			return nil
		}
	}
	if len(names) < minLeaves {
		return nil
	}
	return names
}

func sumZFSIO(pool string, names []string, stats map[string]disk.IOCountersStat) *disk.IOCountersStat {
	if len(names) == 0 {
		return nil
	}
	total := &disk.IOCountersStat{Name: pool}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		stat, ok := stats[name]
		if !ok || seen[name] {
			return nil
		}
		seen[name] = true
		total.ReadBytes += stat.ReadBytes
		total.WriteBytes += stat.WriteBytes
		total.ReadTime += stat.ReadTime
		total.WriteTime += stat.WriteTime
	}
	return total
}
