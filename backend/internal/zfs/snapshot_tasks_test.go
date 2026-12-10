package zfs

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSnapshotTasks_DefaultSeeds(t *testing.T) {
	m := NewManager(true)
	tasks := m.ListSnapshotTasks()
	if len(tasks) < 3 {
		t.Fatalf("expected at least 3 seeded mock snapshot tasks, got %d", len(tasks))
	}

	seen := map[string]bool{}
	for _, task := range tasks {
		seen[task.Dataset] = true
		if task.GetKeepFor() == "" {
			t.Errorf("task %s has empty GetKeepFor", task.ID)
		}
		if task.GetFrequency() == "" {
			t.Errorf("task %s has empty GetFrequency", task.ID)
		}
		if task.GetStateLabel() != "Completed" {
			t.Errorf("expected seeded task %s state Completed, got %s", task.ID, task.GetStateLabel())
		}
	}

	for _, ds := range []string{"DATA", "MEDIA-12TB", "SSD-MIRROR/mail-archiver"} {
		if !seen[ds] {
			t.Errorf("expected seeded task for dataset %s", ds)
		}
	}
}

func TestSnapshotTasks_CRUDValidationAndPersistence(t *testing.T) {
	m := NewManager(true)

	// Invalid dataset name should fail
	if _, err := m.SaveSnapshotTask(SnapshotTask{Dataset: "../etc", LifetimeValue: 2, LifetimeUnit: "week(s)"}); err == nil {
		t.Fatal("expected error for invalid dataset name")
	}
	// Invalid lifetime unit should fail
	if _, err := m.SaveSnapshotTask(SnapshotTask{Dataset: "DATA", LifetimeValue: 2, LifetimeUnit: "centuries"}); err == nil {
		t.Fatal("expected error for invalid lifetime unit")
	}
	// Invalid cron schedule should fail
	if _, err := m.SaveSnapshotTask(SnapshotTask{Dataset: "DATA", LifetimeValue: 2, LifetimeUnit: "week(s)", Schedule: "* *"}); err == nil {
		t.Fatal("expected error for invalid cron schedule")
	}

	// Valid save
	saved, err := m.SaveSnapshotTask(SnapshotTask{
		Dataset:       "DATA/Backup",
		Recursive:     true,
		LifetimeValue: 7,
		LifetimeUnit:  "day(s)",
		NamingSchema:  "auto-%Y-%m-%d_%H-%M",
		Schedule:      "0 0 * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSnapshotTask failed: %v", err)
	}
	if saved.ID == "" {
		t.Fatal("expected generated ID")
	}
	if saved.GetKeepFor() != "7 day(s)" {
		t.Fatalf("expected keep_for '7 day(s)', got %q", saved.GetKeepFor())
	}

	// Toggle
	toggled, err := m.ToggleSnapshotTask(saved.ID, nil)
	if err != nil {
		t.Fatalf("ToggleSnapshotTask failed: %v", err)
	}
	if toggled.Enabled {
		t.Fatal("expected task to toggle to disabled")
	}
	if toggled.GetNextRun() != "Disabled" {
		t.Fatalf("expected Disabled next run when off, got %q", toggled.GetNextRun())
	}

	// Test persistence serialization/deserialization on temp path
	m.mu.Lock()
	m.mockMode = false
	m.snapTaskConfigPath = filepath.Join(t.TempDir(), "snapshot_tasks.json")
	m.saveSnapshotTasksConfigLocked()
	delete(m.snapTasks, saved.ID)
	loaded := m.loadSnapshotTasksConfigLocked()
	_, found := m.snapTasks[saved.ID]
	m.mockMode = true
	m.mu.Unlock()

	if !loaded || !found {
		t.Fatal("expected snapshot task to persist and reload from JSON file")
	}

	// Delete
	if err := m.DeleteSnapshotTask(saved.ID); err != nil {
		t.Fatalf("DeleteSnapshotTask failed: %v", err)
	}
	for _, item := range m.ListSnapshotTasks() {
		if item.ID == saved.ID {
			t.Fatal("deleted task still present in ListSnapshotTasks")
		}
	}
}

func TestSnapshotTasks_RunAndPruneRetention(t *testing.T) {
	m := NewManager(true)

	// Inject old expired auto snapshot, recent auto snapshot, and old manual snapshot
	now := time.Now()
	m.mu.Lock()
	m.mockSnaps = append(m.mockSnaps,
		&Snapshot{
			Name:    "DATA@auto-2020-01-01_00-00",
			Dataset: "DATA",
			Created: now.Add(-30 * 24 * time.Hour),
		},
		&Snapshot{
			Name:    "DATA@auto-recent-keep",
			Dataset: "DATA",
			Created: now.Add(-2 * time.Hour),
		},
		&Snapshot{
			Name:    "DATA@manual-keep",
			Dataset: "DATA",
			Created: now.Add(-45 * 24 * time.Hour),
		},
	)
	m.mu.Unlock()

	task, err := m.SaveSnapshotTask(SnapshotTask{
		Dataset:       "DATA",
		Recursive:     true,
		LifetimeValue: 2,
		LifetimeUnit:  "week(s)",
		NamingSchema:  "auto-%Y-%m-%d_%H-%M",
		Schedule:      "0 0 * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSnapshotTask failed: %v", err)
	}

	ranTask, snapName, err := m.RunSnapshotTask(task.ID)
	if err != nil {
		t.Fatalf("RunSnapshotTask failed: %v", err)
	}
	if !strings.HasPrefix(snapName, "auto-") {
		t.Fatalf("expected created snapshot name to start with 'auto-', got %q", snapName)
	}
	if ranTask.GetStateLabel() != "Completed" {
		t.Fatalf("expected Completed state, got %q", ranTask.GetStateLabel())
	}

	snaps, err := m.ListSnapshots()
	if err != nil {
		t.Fatalf("ListSnapshots failed: %v", err)
	}

	names := map[string]bool{}
	for _, s := range snaps {
		names[s.Name] = true
	}

	if !names["DATA@"+snapName] {
		t.Errorf("expected newly created snapshot DATA@%s to exist", snapName)
	}
	if names["DATA@auto-2020-01-01_00-00"] {
		t.Errorf("expected expired auto snapshot DATA@auto-2020-01-01_00-00 to be pruned")
	}
	if !names["DATA@auto-recent-keep"] {
		t.Errorf("expected recent auto snapshot DATA@auto-recent-keep to be kept")
	}
	if !names["DATA@manual-keep"] {
		t.Errorf("expected non-matching manual snapshot DATA@manual-keep to remain untouched")
	}
}

func TestSnapshotTasks_NoMockSeedInRealMode(t *testing.T) {
	m := &Manager{
		mockMode:           false,
		snapTasks:          make(map[string]*SnapshotTask),
		snapTaskConfigPath: filepath.Join(t.TempDir(), "nonexistent_snapshot_tasks.json"),
	}
	m.mu.Lock()
	m.initSnapshotTasksLocked()
	m.mu.Unlock()

	if len(m.snapTasks) != 0 {
		t.Fatalf("expected 0 mock snapshot tasks in non-mock mode when config is missing, got %d", len(m.snapTasks))
	}
}

func TestSnapshotTasks_CronMatchingAndNamingSchema(t *testing.T) {
	tm := time.Date(2026, time.November, 15, 14, 30, 0, 0, time.UTC) // Sunday (weekday=0)

	if got := expandNamingSchema("auto-%Y-%m-%d_%H-%M-%S", tm); got != "auto-2026-11-15_14-30-00" {
		t.Errorf("expandNamingSchema full = %q", got)
	}
	if got := namingSchemaPrefix("daily-%Y-%m-%d"); got != "daily-" {
		t.Errorf("namingSchemaPrefix = %q, want daily-", got)
	}

	cases := []struct {
		expr string
		tm   time.Time
		want bool
	}{
		{"30 14 * * *", tm, true},
		{"*/15 10-16 * * 0", tm, true},
		{"*/15 10-16 * * 7", tm, true}, // Sunday via 7
		{"0,30 14 15 11 *", tm, true},
		{"45 14 * * *", tm, false},
		{"30 14 * * 1-5", tm, false},
	}
	for _, tc := range cases {
		if got := matchesCronSchedule(tc.expr, tc.tm); got != tc.want {
			t.Errorf("matchesCronSchedule(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}

	next := computeNextCronTime("0 15 * * *", tm)
	if next.Hour() != 15 || next.Minute() != 0 {
		t.Errorf("computeNextCronTime = %v, want 15:00", next)
	}

	if u, err := normalizeLifetimeUnit("weeks"); err != nil || u != "week(s)" {
		t.Errorf("normalizeLifetimeUnit(weeks) = %q, %v", u, err)
	}
}

func TestSnapshotScheduler_EveryMinuteCronDoesNotSkipAdjacentMinutes(t *testing.T) {
	m := NewManager(true)

	task, err := m.SaveSnapshotTask(SnapshotTask{
		Dataset:       "DATA",
		Recursive:     false,
		LifetimeValue: 1,
		LifetimeUnit:  "day(s)",
		NamingSchema:  "every-%Y-%m-%d_%H-%M-%S",
		Schedule:      "* * * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSnapshotTask failed: %v", err)
	}

	// Simulate two scheduler ticks separated by only 4 seconds across a minute boundary (12:00:58 -> 12:01:02).
	t1 := time.Date(2026, time.November, 12, 12, 0, 58, 0, time.UTC)
	if ran := m.runDueSnapshotTasks(t1); ran == 0 {
		t.Fatalf("expected task to execute on initial minute tick %v", t1)
	}

	// Simulate LastRun occurring at the end of minute 12:00.
	m.mu.Lock()
	m.snapTasks[task.ID].LastRun = t1
	m.mu.Unlock()

	// Same minute (12:00:59) should NOT double trigger.
	tSameMin := time.Date(2026, time.November, 12, 12, 0, 59, 0, time.UTC)
	if !sameCronMinute(t1, tSameMin) {
		t.Fatalf("expected %v and %v to be in same cron minute", t1, tSameMin)
	}

	// Adjacent minute (12:01:02 — only 4 seconds later) MUST NOT be skipped!
	tNextMin := time.Date(2026, time.November, 12, 12, 1, 2, 0, time.UTC)
	if sameCronMinute(t1, tNextMin) {
		t.Fatalf("expected %v and %v to be in different cron minutes", t1, tNextMin)
	}
	if ran := m.runDueSnapshotTasks(tNextMin); ran == 0 {
		t.Fatalf("expected * * * * * task to execute on adjacent minute %v even <55s after %v", tNextMin, t1)
	}
}

func TestSnapshotTasks_PruneWithPercentLeadingSchema(t *testing.T) {
	if !matchesNamingSchema("%Y-%m-%d_daily", "2025-01-15_daily") {
		t.Fatalf("expected 2025-01-15_daily to match %%Y-%%m-%%d_daily")
	}
	if matchesNamingSchema("%Y-%m-%d_daily", "manual-important-backup") {
		t.Fatalf("expected manual-important-backup NOT to match %%Y-%%m-%%d_daily")
	}
	if matchesNamingSchema("%Y-%m-%d_daily", "auto-2025-01-15_00-00") {
		t.Fatalf("expected auto-2025-01-15_00-00 NOT to match %%Y-%%m-%%d_daily")
	}

	m := NewManager(true)
	now := time.Now()

	// Add an expired manual snapshot and an expired matching daily snapshot on DATA
	m.mu.Lock()
	m.mockSnaps = append(m.mockSnaps,
		&Snapshot{
			Name:    "DATA@manual-keep-forever",
			Dataset: "DATA",
			Created: now.Add(-72 * time.Hour),
		},
		&Snapshot{
			Name:    "DATA@2025-01-01_daily",
			Dataset: "DATA",
			Created: now.Add(-72 * time.Hour),
		},
	)
	m.mu.Unlock()

	task := &SnapshotTask{
		Dataset:       "DATA",
		Schedule:      "0 0 * * *",
		LifetimeValue: 1,
		LifetimeUnit:  "day(s)",
		NamingSchema:  "%Y-%m-%d_daily",
		Enabled:       true,
	}
	m.pruneExpiredSnapshots(task, now)

	snaps, err := m.ListSnapshots()
	if err != nil {
		t.Fatalf("ListSnapshots failed: %v", err)
	}
	var foundManual, foundExpiredDaily bool
	for _, s := range snaps {
		if s.Name == "DATA@manual-keep-forever" {
			foundManual = true
		}
		if s.Name == "DATA@2025-01-01_daily" {
			foundExpiredDaily = true
		}
	}
	if !foundManual {
		t.Fatalf("CRITICAL: pruneExpiredSnapshots with %%Y-%%m-%%d_daily deleted unrelated manual snapshot!")
	}
	if foundExpiredDaily {
		t.Fatalf("expected expired matching snapshot DATA@2025-01-01_daily to be pruned")
	}
}

func TestSnapshotTasks_LargeRetentionDoesNotOverflowOrDeleteSnapshots(t *testing.T) {
	m := NewManager(true)
	now := time.Now()

	task, err := m.SaveSnapshotTask(SnapshotTask{
		Dataset:       "DATA",
		Recursive:     false,
		LifetimeValue: 999,
		LifetimeUnit:  "year(s)",
		NamingSchema:  "keepforever-%Y-%m-%d_%H-%M",
		Schedule:      "0 0 * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSnapshotTask(999 years) failed: %v", err)
	}

	cutoff := task.retentionCutoff(now)
	if !cutoff.Before(now) {
		t.Fatalf("CRITICAL: retentionCutoff(999 years) overflowed or returned future time: %v (now=%v)", cutoff, now)
	}

	_, snapName, err := m.RunSnapshotTask(task.ID)
	if err != nil {
		t.Fatalf("RunSnapshotTask failed: %v", err)
	}
	snaps, err := m.ListSnapshots()
	if err != nil {
		t.Fatalf("ListSnapshots failed: %v", err)
	}
	found := false
	for _, s := range snaps {
		if s.Name == "DATA@"+snapName {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("CRITICAL: newly created snapshot DATA@%s was immediately pruned due to retention overflow!", snapName)
	}
}

func TestSnapshotTasks_MatchesNamingSchemaDoesNotCrossDeleteOtherTasks(t *testing.T) {
	if !matchesNamingSchema("auto-%Y-%m-%d", "auto-2026-01-15") {
		t.Fatal("expected exact match for daily schema")
	}
	if !matchesNamingSchema("auto-%Y-%m-%d", "auto-2026-01-15_dup05") {
		t.Fatal("expected collision suffix match for daily schema")
	}
	if matchesNamingSchema("auto-%Y-%m-%d", "auto-2026-01-15-12-30") {
		t.Fatal("CRITICAL: daily schema must NOT match hourly snapshot auto-2026-01-15-12-30")
	}
}

func TestZfsReplicationLifecycle(t *testing.T) {
	m := NewManager(true)

	// Reject identical local source/target
	if _, err := m.SaveReplicationTask(&ReplicationTask{
		SourceDataset: "DATA/Fileshare",
		TargetDataset: "DATA/Fileshare",
		Transport:     "LOCAL",
	}); err == nil {
		t.Fatal("expected error for identical local source & target dataset")
	}

	// Reject bare pool root for local replication
	if _, err := m.SaveReplicationTask(&ReplicationTask{
		SourceDataset: "SSD-MIRROR",
		TargetDataset: "MEDIA-12TB",
		Transport:     "LOCAL",
	}); err == nil {
		t.Fatal("expected error for bare pool root target in local replication")
	}

	// Verify zfs receive args for LOCAL (mounted + -x mountpoint when recursive) vs SSH (-Fu)
	localRecArgs := strings.Join(buildZfsReceiveArgs(ReplicationTask{
		Transport:     "LOCAL",
		TargetDataset: "MEDIA-12TB/replica/SSD-MIRROR",
		Recursive:     true,
	}), " ")
	if strings.Contains(localRecArgs, "-Fu") || strings.Contains(localRecArgs, " -u") {
		t.Errorf("LOCAL receive args must not include -u (keeps target mounted), got %q", localRecArgs)
	}
	if !strings.Contains(localRecArgs, "-x mountpoint") {
		t.Errorf("LOCAL recursive receive args should include '-x mountpoint', got %q", localRecArgs)
	}
	localSingleArgs := strings.Join(buildZfsReceiveArgs(ReplicationTask{
		Transport:     "LOCAL",
		TargetDataset: "MEDIA-12TB/replica/SSD-MIRROR",
		Recursive:     false,
	}), " ")
	if strings.Contains(localSingleArgs, "-u") || strings.Contains(localSingleArgs, "-x") {
		t.Errorf("LOCAL non-recursive receive args should just be 'receive -F <target>', got %q", localSingleArgs)
	}
	sshRecvArgs := strings.Join(buildZfsReceiveArgs(ReplicationTask{
		Transport:     "SSH",
		TargetDataset: "BACKUP/Fileshare",
		Recursive:     true,
	}), " ")
	if !strings.Contains(sshRecvArgs, "-F -u BACKUP/Fileshare") {
		t.Errorf("SSH receive args should include '-F -u', got %q", sshRecvArgs)
	}

	// Verify SSH validation + zfs send arg construction
	sshTask, err := m.SaveReplicationTask(&ReplicationTask{
		Name:          "Remote Offsite Replica",
		SourceDataset: "DATA/Fileshare",
		TargetDataset: "BACKUP/Fileshare",
		Transport:     "SSH",
		SSHHost:       "192.168.2.210",
		SSHPort:       22,
		SSHUser:       "root",
		Recursive:     true,
		Compressed:    true,
		RawSend:       true,
		Schedule:      "0 3 * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveReplicationTask(SSH) failed: %v", err)
	}
	sendArgs := buildZfsSendArgs(*sshTask, "DATA/Fileshare@repl-1", "DATA/Fileshare@repl-2")
	joined := strings.Join(sendArgs, " ")
	for _, want := range []string{"send", "-R", "-c", "-w", "-i DATA/Fileshare@repl-1", "DATA/Fileshare@repl-2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in zfs send args, got %q", want, joined)
		}
	}

	if err := m.RunReplicationTask(sshTask.ID); err != nil {
		t.Fatalf("RunReplicationTask failed: %v", err)
	}
	time.Sleep(900 * time.Millisecond)
	tasks := m.ListReplicationTasks()
	var foundCompleted bool
	for _, item := range tasks {
		if item.ID == sshTask.ID && item.State == "COMPLETED" && item.LastSnapshot != "" {
			foundCompleted = true
		}
	}
	if !foundCompleted {
		t.Fatal("expected mock replication task to reach COMPLETED with LastSnapshot recorded")
	}

	pubKey, err := m.GetOrGenerateReplicationSSHKey()
	if err != nil || !strings.HasPrefix(pubKey, "ssh-ed25519 ") {
		t.Fatalf("GetOrGenerateReplicationSSHKey returned unexpected key: %q err=%v", pubKey, err)
	}
}

func TestBuildReplicationSnapTag_UniquePerTaskAtSameSecond(t *testing.T) {
	now := time.Unix(1796685314, 0)
	tagA := buildReplicationSnapTag("repl_1111aaaa", now)
	tagB := buildReplicationSnapTag("repl_2222bbbb", now)
	if tagA == tagB {
		t.Fatalf("two tasks scheduled at the exact same second must not share a snapshot tag: %q == %q", tagA, tagB)
	}
	if tagA != "repl-1111aaaa-1796685314" {
		t.Fatalf("unexpected tagA format: %q", tagA)
	}
	if tagB != "repl-2222bbbb-1796685314" {
		t.Fatalf("unexpected tagB format: %q", tagB)
	}
}

func TestReplicationBusyRecoveryHelpers(t *testing.T) {
	if !isReplicationBusyError("receive: cannot receive incremental stream: dataset is busy") {
		t.Fatal("expected dataset is busy to be detected as busy error")
	}
	if isReplicationBusyError("receive: cannot receive incremental stream: destination has been modified") {
		t.Fatal("unrelated ZFS error must not be classified as busy")
	}

	srcMPs := map[string]bool{
		"/mnt/SSD-MIRROR":               true,
		"/mnt/SSD-MIRROR/paperless-ngx": true,
	}
	mounts := []zfsMountEntry{
		{name: "DATA/replica/SSD-MIRROR/paperless-ngx", mountpoint: "/mnt/SSD-MIRROR/paperless-ngx", mounted: true},
		{name: "DATA/replica/SSD-MIRROR/mail-archiver", mountpoint: "/mnt/DATA/replica/SSD-MIRROR/mail-archiver", mounted: true},
		{name: "DATA/replica/SSD-MIRROR", mountpoint: "/mnt/DATA/replica/SSD-MIRROR", mounted: true},
	}
	safe := filterNonCollidingTargetMounts(mounts, srcMPs)
	if len(safe) != 2 {
		t.Fatalf("expected colliding source mountpoint to be filtered out, got %+v", safe)
	}
	for _, entry := range safe {
		if entry.mountpoint == "/mnt/SSD-MIRROR/paperless-ngx" {
			t.Fatalf("CRITICAL: live source mountpoint %q must never be included in target unmount list", entry.mountpoint)
		}
	}
}

func TestSnapshotTask_ExcludeChildDatasets(t *testing.T) {
	m := NewManager(true)
	m.mu.Lock()
	m.mockDS["DATA/replica"] = &Dataset{Name: "DATA/replica", Pool: "DATA", Mountpoint: "/mnt/DATA/replica"}
	m.mockDS["DATA/replica/SSD-MIRROR"] = &Dataset{Name: "DATA/replica/SSD-MIRROR", Pool: "DATA", Mountpoint: "/mnt/DATA/replica/SSD-MIRROR"}
	m.mu.Unlock()

	saved, err := m.SaveSnapshotTask(SnapshotTask{
		Dataset:       "DATA",
		Recursive:     true,
		Exclude:       ParseSnapshotExcludeDatasets("DATA", "replica, DATA/replica/**"),
		LifetimeValue: 2,
		LifetimeUnit:  "week(s)",
		NamingSchema:  "excl-%Y-%m-%d_%H-%M",
		Schedule:      "0 0 * * *",
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveSnapshotTask failed: %v", err)
	}
	if len(saved.Exclude) != 1 || saved.Exclude[0] != "DATA/replica" {
		t.Fatalf("expected normalized Exclude=[DATA/replica], got %v", saved.Exclude)
	}

	_, snapName, err := m.RunSnapshotTask(saved.ID)
	if err != nil {
		t.Fatalf("RunSnapshotTask failed: %v", err)
	}

	snaps, err := m.ListSnapshots()
	if err != nil {
		t.Fatalf("ListSnapshots failed: %v", err)
	}
	var sawRoot, sawFileshare, sawExcluded bool
	for _, s := range snaps {
		if !strings.HasSuffix(s.Name, "@"+snapName) {
			continue
		}
		if s.Dataset == "DATA" {
			sawRoot = true
		}
		if strings.HasPrefix(s.Dataset, "DATA/Fileshare") {
			sawFileshare = true
		}
		if s.Dataset == "DATA/replica" || strings.HasPrefix(s.Dataset, "DATA/replica/") {
			sawExcluded = true
		}
	}
	if !sawRoot || !sawFileshare {
		t.Fatalf("expected snapshots on DATA and DATA/Fileshare, sawRoot=%v sawFileshare=%v", sawRoot, sawFileshare)
	}
	if sawExcluded {
		t.Fatal("CRITICAL: excluded child dataset DATA/replica (or descendant) received a snapshot")
	}
}







