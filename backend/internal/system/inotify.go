package system

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	RecommendedInotifyWatches      = 1048576
	RecommendedInotifyInstances    = 1024
	RecommendedInotifyQueuedEvents = 65536

	defaultInotifyProcDir    = "/proc/sys/fs/inotify"
	defaultInotifySysctlPath = "/etc/sysctl.d/99-debian-nas-inotify.conf"
)

// InotifyStatus reports the host kernel's active fs.inotify limits used by Samba and Docker bind-mount watchers.
type InotifyStatus struct {
	MaxUserWatches   int  `json:"max_user_watches"`
	MaxUserInstances int  `json:"max_user_instances"`
	MaxQueuedEvents  int  `json:"max_queued_events"`
	Healthy          bool `json:"healthy"`
}

func (c *Collector) inotifyDirs() (string, string) {
	procDir := c.inotifyProcDir
	if procDir == "" {
		procDir = defaultInotifyProcDir
	}
	sysctlPath := c.inotifySysctlPath
	if sysctlPath == "" {
		sysctlPath = defaultInotifySysctlPath
	}
	return procDir, sysctlPath
}

func readIntFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// GetInotifyStatus reads current fs.inotify limits without triggering heavy telemetry collection.
func (c *Collector) GetInotifyStatus() InotifyStatus {
	if c.mockMode {
		return InotifyStatus{
			MaxUserWatches:   RecommendedInotifyWatches,
			MaxUserInstances: RecommendedInotifyInstances,
			MaxQueuedEvents:  RecommendedInotifyQueuedEvents,
			Healthy:          true,
		}
	}
	procDir, _ := c.inotifyDirs()
	st := InotifyStatus{
		MaxUserWatches:   readIntFile(filepath.Join(procDir, "max_user_watches")),
		MaxUserInstances: readIntFile(filepath.Join(procDir, "max_user_instances")),
		MaxQueuedEvents:  readIntFile(filepath.Join(procDir, "max_queued_events")),
	}
	st.Healthy = st.MaxUserWatches >= 524288 && st.MaxUserInstances >= 512 && st.MaxQueuedEvents >= 32768
	return st
}

// EnsureInotifyLimits persists and applies high fs.inotify limits so SMB -> ZFS -> Docker bind-mounts never drop IN_CLOSE_WRITE events.
func (c *Collector) EnsureInotifyLimits() error {
	if c.mockMode {
		return nil
	}
	procDir, sysctlPath := c.inotifyDirs()
	if procDir == defaultInotifyProcDir && runtime.GOOS != "linux" {
		return nil
	}

	curWatches := readIntFile(filepath.Join(procDir, "max_user_watches"))
	curInstances := readIntFile(filepath.Join(procDir, "max_user_instances"))
	curQueued := readIntFile(filepath.Join(procDir, "max_queued_events"))

	targetWatches := curWatches
	if targetWatches < RecommendedInotifyWatches {
		targetWatches = RecommendedInotifyWatches
	}
	targetInstances := curInstances
	if targetInstances < RecommendedInotifyInstances {
		targetInstances = RecommendedInotifyInstances
	}
	targetQueued := curQueued
	if targetQueued < RecommendedInotifyQueuedEvents {
		targetQueued = RecommendedInotifyQueuedEvents
	}

	if curWatches >= RecommendedInotifyWatches && curInstances >= RecommendedInotifyInstances && curQueued >= RecommendedInotifyQueuedEvents {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(sysctlPath), 0755); err == nil {
		conf := fmt.Sprintf("# Managed by Debian NAS - ensure Docker/Paperless/SMB host inotify events remain reliable\nfs.inotify.max_user_watches = %d\nfs.inotify.max_user_instances = %d\nfs.inotify.max_queued_events = %d\n",
			targetWatches, targetInstances, targetQueued)
		_ = os.WriteFile(sysctlPath, []byte(conf), 0644)
	}

	var firstErr error
	pairs := []struct {
		file string
		val  int
	}{
		{"max_user_watches", targetWatches},
		{"max_user_instances", targetInstances},
		{"max_queued_events", targetQueued},
	}
	for _, p := range pairs {
		full := filepath.Join(procDir, p.file)
		if err := os.WriteFile(full, []byte(fmt.Sprintf("%d\n", p.val)), 0644); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
