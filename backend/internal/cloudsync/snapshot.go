package cloudsync

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const cloudSyncSnapRootDir = "/run/nas-cloudsync-snap"
const cloudSyncSnapPrefix = "nas-cs-"

type zfsDatasetMount struct {
	Name       string
	Mountpoint string
}

func parseZfsDatasetList(raw string) []zfsDatasetMount {
	var out []zfsDatasetMount
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			fields = strings.Fields(line)
		}
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		mp := filepath.ToSlash(filepath.Clean(strings.TrimSpace(fields[1])))
		if name == "" || mp == "" || mp == "-" || mp == "none" || mp == "legacy" || !strings.HasPrefix(mp, "/") {
			continue
		}
		out = append(out, zfsDatasetMount{Name: name, Mountpoint: mp})
	}
	return out
}

// resolveZfsSnapshotTargets finds the ZFS dataset owning srcPath and any descendant datasets mounted inside srcPath.
// Child datasets are returned shallowest-first so nested bind mounts stack in valid parent -> child order.
func resolveZfsSnapshotTargets(datasets []zfsDatasetMount, srcPath string) (owner zfsDatasetMount, relSubPath string, children []zfsDatasetMount, err error) {
	cleanSrc := filepath.ToSlash(filepath.Clean(strings.TrimSpace(srcPath)))
	if cleanSrc == "" || !strings.HasPrefix(cleanSrc, "/") {
		return owner, "", nil, fmt.Errorf("invalid source path '%s' for ZFS snapshot", srcPath)
	}

	bestLen := -1
	for _, ds := range datasets {
		mp := strings.TrimRight(ds.Mountpoint, "/")
		if mp == "" {
			mp = "/"
		}
		if cleanSrc == mp || strings.HasPrefix(cleanSrc, mp+"/") {
			if len(mp) > bestLen {
				bestLen = len(mp)
				owner = ds
				owner.Mountpoint = mp
			}
		}
	}
	if bestLen < 0 || owner.Name == "" {
		return owner, "", nil, fmt.Errorf("UseSnapshot enabled, but '%s' is not located on a mounted ZFS filesystem", srcPath)
	}

	if cleanSrc != owner.Mountpoint {
		relSubPath = strings.TrimPrefix(strings.TrimPrefix(cleanSrc, owner.Mountpoint), "/")
	}

	srcPrefix := strings.TrimRight(cleanSrc, "/") + "/"
	for _, ds := range datasets {
		mp := strings.TrimRight(ds.Mountpoint, "/")
		if strings.HasPrefix(mp, srcPrefix) && (ds.Name == owner.Name || strings.HasPrefix(ds.Name, owner.Name+"/")) {
			children = append(children, zfsDatasetMount{Name: ds.Name, Mountpoint: mp})
		}
	}

	sort.Slice(children, func(i, j int) bool {
		di := strings.Count(children[i].Mountpoint, "/")
		dj := strings.Count(children[j].Mountpoint, "/")
		if di != dj {
			return di < dj
		}
		return children[i].Mountpoint < children[j].Mountpoint
	})

	return owner, relSubPath, children, nil
}

func sanitizeSnapTagToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 24 {
			break
		}
	}
	if b.Len() == 0 {
		return "job"
	}
	return b.String()
}

func runSysCmd(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// isChildPathExcluded returns true when a nested child dataset relative path (e.g. "replica" or "replica/SSD-MIRROR")
// is matched by any user-configured rclone exclude pattern (e.g. "replica/**", "replica/", "replica", "/replica/**").
func isChildPathExcluded(relChild string, excludes []string) bool {
	rel := strings.Trim(filepath.ToSlash(strings.TrimSpace(relChild)), "/")
	if rel == "" || len(excludes) == 0 {
		return false
	}
	for _, raw := range excludes {
		pat := strings.TrimSpace(filepath.ToSlash(raw))
		pat = strings.TrimPrefix(pat, "/")
		if pat == "" {
			continue
		}
		base := strings.TrimSuffix(pat, "/**")
		base = strings.TrimSuffix(base, "/*")
		base = strings.TrimSuffix(base, "/")
		if base == "" {
			continue
		}
		if rel == base || strings.HasPrefix(rel, base+"/") {
			return true
		}
	}
	return false
}

// prepareZfsSnapshotSource takes a recursive read-only ZFS snapshot for srcPath, constructs a consistent
// read-only bind-mount staging tree (including any nested child ZFS datasets), and returns the staging path
// plus a guaranteed idempotent cleanup function that unmounts all mounts and destroys the temporary snapshot.
func prepareZfsSnapshotSource(srcPath, jobID string, excludes []string) (effectiveSrc string, snapFullName string, cleanup func(), err error) {
	noop := func() {}
	if runtime.GOOS != "linux" {
		return srcPath, "", noop, nil
	}

	out, listErr := runSysCmd(10*time.Second, "zfs", "list", "-H", "-p", "-o", "name,mountpoint", "-t", "filesystem")
	if listErr != nil {
		return "", "", noop, fmt.Errorf("failed to list ZFS datasets for snapshot: %v (%s)", listErr, strings.TrimSpace(string(out)))
	}

	datasets := parseZfsDatasetList(string(out))
	owner, relSubPath, children, resErr := resolveZfsSnapshotTargets(datasets, srcPath)
	if resErr != nil {
		return "", "", noop, resErr
	}

	snapTag := fmt.Sprintf("%s%s-%d", cloudSyncSnapPrefix, sanitizeSnapTagToken(jobID), time.Now().Unix())
	snapFullName = owner.Name + "@" + snapTag
	stagingDir := filepath.Join(cloudSyncSnapRootDir, fmt.Sprintf("%s-%d", sanitizeSnapTagToken(jobID), time.Now().UnixNano()))

	if snapOut, snapErr := runSysCmd(30*time.Second, "zfs", "snapshot", "-r", snapFullName); snapErr != nil {
		return "", "", noop, fmt.Errorf("failed to create recursive ZFS snapshot %s: %v (%s)", snapFullName, snapErr, strings.TrimSpace(string(snapOut)))
	}

	var mountedPaths []string
	var once sync.Once
	cleanup = func() {
		once.Do(func() {
			for i := len(mountedPaths) - 1; i >= 0; i-- {
				mp := mountedPaths[i]
				if _, uErr := runSysCmd(10*time.Second, "umount", mp); uErr != nil {
					_, _ = runSysCmd(10*time.Second, "umount", "-l", mp)
				}
			}
			_ = os.RemoveAll(stagingDir)
			if _, dErr := runSysCmd(30*time.Second, "zfs", "destroy", "-r", snapFullName); dErr != nil {
				// Retry once after brief settle in case kernel snapshot unmount lags slightly
				time.Sleep(500 * time.Millisecond)
				_, _ = runSysCmd(30*time.Second, "zfs", "destroy", "-r", snapFullName)
			}
		})
	}

	ownerSnapRoot := filepath.Join(owner.Mountpoint, ".zfs", "snapshot", snapTag)
	if _, statErr := os.Stat(ownerSnapRoot); statErr != nil {
		cleanup()
		return "", "", noop, fmt.Errorf("ZFS snapshot directory unavailable at %s: %v", ownerSnapRoot, statErr)
	}
	ownerSnapTarget := ownerSnapRoot
	if relSubPath != "" {
		ownerSnapTarget = filepath.Join(ownerSnapRoot, filepath.FromSlash(relSubPath))
		if _, statErr := os.Stat(ownerSnapTarget); statErr != nil {
			cleanup()
			return "", "", noop, fmt.Errorf("source subpath unavailable in snapshot at %s: %v", ownerSnapTarget, statErr)
		}
	}

	if mkErr := os.MkdirAll(stagingDir, 0700); mkErr != nil {
		cleanup()
		return "", "", noop, fmt.Errorf("failed creating snapshot staging dir %s: %w", stagingDir, mkErr)
	}

	if bOut, bErr := runSysCmd(15*time.Second, "mount", "--bind", ownerSnapTarget, stagingDir); bErr != nil {
		cleanup()
		return "", "", noop, fmt.Errorf("failed mounting root snapshot staging dir: %v (%s)", bErr, strings.TrimSpace(string(bOut)))
	}
	mountedPaths = append(mountedPaths, stagingDir)

	cleanSrc := filepath.ToSlash(filepath.Clean(srcPath))
	for _, child := range children {
		relChild := strings.TrimPrefix(child.Mountpoint, strings.TrimRight(cleanSrc, "/")+"/")
		if relChild == "" || relChild == child.Mountpoint || isChildPathExcluded(relChild, excludes) {
			continue
		}
		childSnapRoot := filepath.Join(child.Mountpoint, ".zfs", "snapshot", snapTag)
		if _, statErr := os.Stat(childSnapRoot); statErr != nil {
			// Skip unmounted/empty child dataset if it has no snapshot
			continue
		}
		childStageTarget := filepath.Join(stagingDir, filepath.FromSlash(relChild))
		if info, statErr := os.Stat(childStageTarget); statErr == nil && info.IsDir() {
			if cOut, cErr := runSysCmd(15*time.Second, "mount", "--bind", childSnapRoot, childStageTarget); cErr == nil {
				mountedPaths = append(mountedPaths, childStageTarget)
			} else {
				cleanup()
				return "", "", noop, fmt.Errorf("failed mounting child dataset snapshot %s: %v (%s)", child.Name, cErr, strings.TrimSpace(string(cOut)))
			}
		}
	}

	return stagingDir, snapFullName, cleanup, nil
}

// CleanupOrphanedSnapshotMounts removes any leftover staging bind mounts and temporary @nas-cs-* ZFS snapshots
// left behind by an unclean shutdown or power loss.
func CleanupOrphanedSnapshotMounts() {
	if runtime.GOOS != "linux" {
		return
	}
	if data, err := os.ReadFile("/proc/mounts"); err == nil {
		var mounts []string
		sc := bufio.NewScanner(strings.NewReader(string(data)))
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) >= 2 && strings.HasPrefix(fields[1], cloudSyncSnapRootDir+"/") {
				mounts = append(mounts, fields[1])
			}
		}
		// Unmount deepest paths first
		sort.Slice(mounts, func(i, j int) bool {
			return len(mounts[i]) > len(mounts[j])
		})
		for _, mp := range mounts {
			if _, uErr := runSysCmd(10*time.Second, "umount", mp); uErr != nil {
				_, _ = runSysCmd(10*time.Second, "umount", "-l", mp)
			}
		}
	}
	_ = os.RemoveAll(cloudSyncSnapRootDir)

	if out, err := runSysCmd(10*time.Second, "zfs", "list", "-H", "-t", "snapshot", "-o", "name"); err == nil {
		var snaps []string
		sc := bufio.NewScanner(strings.NewReader(string(out)))
		for sc.Scan() {
			snap := strings.TrimSpace(sc.Text())
			if idx := strings.Index(snap, "@"); idx != -1 {
				if strings.HasPrefix(snap[idx+1:], cloudSyncSnapPrefix) {
					snaps = append(snaps, snap)
				}
			}
		}
		// Destroy child snapshots before parent snapshots
		sort.Slice(snaps, func(i, j int) bool {
			return len(snaps[i]) > len(snaps[j])
		})
		for _, snap := range snaps {
			_, _ = runSysCmd(15*time.Second, "zfs", "destroy", snap)
		}
	}
}
