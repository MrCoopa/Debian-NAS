package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureInotifyLimits_UpgradesLowLimitsAndPersistsSysctl(t *testing.T) {
	tmpDir := t.TempDir()
	procDir := filepath.Join(tmpDir, "proc_inotify")
	if err := os.MkdirAll(procDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Simulate low Debian defaults
	_ = os.WriteFile(filepath.Join(procDir, "max_user_watches"), []byte("8192\n"), 0644)
	_ = os.WriteFile(filepath.Join(procDir, "max_user_instances"), []byte("128\n"), 0644)
	_ = os.WriteFile(filepath.Join(procDir, "max_queued_events"), []byte("16384\n"), 0644)

	sysctlFile := filepath.Join(tmpDir, "sysctl.d", "99-debian-nas-inotify.conf")
	c := &Collector{
		mockMode:          false,
		inotifyProcDir:    procDir,
		inotifySysctlPath: sysctlFile,
	}

	before := c.GetInotifyStatus()
	if before.Healthy || before.MaxUserWatches != 8192 {
		t.Fatalf("expected unhealthy low inotify status before ensure, got %+v", before)
	}

	if err := c.EnsureInotifyLimits(); err != nil {
		t.Fatalf("EnsureInotifyLimits failed: %v", err)
	}

	after := c.GetInotifyStatus()
	if !after.Healthy || after.MaxUserWatches != RecommendedInotifyWatches || after.MaxUserInstances != RecommendedInotifyInstances || after.MaxQueuedEvents != RecommendedInotifyQueuedEvents {
		t.Fatalf("expected healthy upgraded inotify status after ensure, got %+v", after)
	}

	confBytes, err := os.ReadFile(sysctlFile)
	if err != nil {
		t.Fatalf("expected persisted sysctl file %s: %v", sysctlFile, err)
	}
	confStr := string(confBytes)
	for _, want := range []string{
		"fs.inotify.max_user_watches = 1048576",
		"fs.inotify.max_user_instances = 1024",
		"fs.inotify.max_queued_events = 65536",
	} {
		if !strings.Contains(confStr, want) {
			t.Errorf("expected %q in sysctl conf, got:\n%s", want, confStr)
		}
	}
}
