package cloudsync

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCloudSync_JobFormattingCronAndSavePreservation(t *testing.T) {
	m := NewManager(true, "")

	newJob := &SyncJob{
		Name:         "nightly-docs",
		Description:  "Nightly Docs",
		SourcePath:   "/mnt/tank/docs",
		RemoteTarget: "b2_backup:docs",
		Direction:    DirectionPush,
		Schedule:     "0 2 * * *",
		Status:       StatusIdle,
		Enabled:      false,
	}
	if err := m.SaveJob(newJob); err != nil {
		t.Fatalf("SaveJob failed: %v", err)
	}
	if newJob.GetLastRun() != "Never" {
		t.Fatalf("expected brand-new job LastRun to be 'Never', got %q", newJob.GetLastRun())
	}
	if newJob.GetNextRun() != "Disabled" {
		t.Fatalf("expected disabled job NextRun to be 'Disabled', got %q", newJob.GetNextRun())
	}
	if newJob.GetStateClass() != "idle" || newJob.GetStateLabel() != "Idle" {
		t.Fatalf("expected StatusIdle to render idle/Idle, got %s/%s", newJob.GetStateClass(), newJob.GetStateLabel())
	}

	// Simulate completed run, then save an edit without passing LastRun/Status -> preserved
	runAt := time.Now().Add(-2 * time.Hour)
	newJob.LastRun = runAt
	newJob.Status = StatusSuccess
	newJob.LastMessage = "Completed: 12 GB"
	newJob.Enabled = true
	if err := m.SaveJob(&SyncJob{
		ID:           newJob.ID,
		Name:         "nightly-docs",
		Description:  "Nightly Docs Updated",
		SourcePath:   "/mnt/tank/docs",
		RemoteTarget: "b2_backup:docs",
		Direction:    DirectionPush,
		Schedule:     "*/15 * * * *",
		Status:       StatusIdle,
		Enabled:      true,
	}); err != nil {
		t.Fatalf("SaveJob edit failed: %v", err)
	}
	jobs, _ := m.ListJobs()
	var edited *SyncJob
	for _, j := range jobs {
		if j.ID == newJob.ID {
			edited = j
			break
		}
	}
	if edited == nil {
		t.Fatalf("edited job %s missing", newJob.ID)
	}
	if edited.LastRun.IsZero() || edited.Status != StatusSuccess {
		t.Fatalf("expected edit to preserve LastRun and StatusSuccess, got LastRun=%v Status=%s", edited.LastRun, edited.Status)
	}
	if edited.GetStateClass() != "completed" || edited.GetNextRun() == "Disabled" {
		t.Fatalf("expected completed state and active next run, got class=%q next=%q", edited.GetStateClass(), edited.GetNextRun())
	}

	// Verify interval/hourly schedule matcher works for */15 and 0 * * * *
	tm15 := time.Date(2026, time.November, 12, 10, 30, 0, 0, time.UTC)
	if !matchSchedule("*/15 * * * *", tm15) {
		t.Fatalf("expected */15 * * * * to match :30")
	}
	if matchSchedule("0 * * * *", tm15) {
		t.Fatalf("did not expect 0 * * * * to match :30")
	}
	tmHour := time.Date(2026, time.November, 12, 10, 0, 0, 0, time.UTC)
	if !matchSchedule("0 * * * *", tmHour) {
		t.Fatalf("expected 0 * * * * to match :00")
	}

	// Reject malformed cron expressions
	if err := m.SaveJob(&SyncJob{Name: "bad", Schedule: "bad cron"}); err == nil {
		t.Fatalf("expected invalid schedule to fail SaveJob")
	}
}

func TestCloudSync_RemoteManagementAndTransferModes(t *testing.T) {
	m := NewManager(true, "")

	// 1. Create SFTP Hetzner remote
	err := m.CreateRemote(CreateRemoteRequest{
		Name: "my_hetzner",
		Type: "sftp",
		Host: "u123456.your-storagebox.de",
		User: "u123456",
		Port: 23,
		Pass: "secret",
	})
	if err != nil {
		t.Fatalf("CreateRemote SFTP failed: %v", err)
	}

	// 2. Create Crypt remote wrapping hetzner
	err = m.CreateRemote(CreateRemoteRequest{
		Name:     "my_hetzner_crypt",
		Type:     "crypt",
		Remote:   "my_hetzner:Backup",
		Password: "enc_password",
		Salt:     "enc_salt",
	})
	if err != nil {
		t.Fatalf("CreateRemote Crypt failed: %v", err)
	}

	remotes, err := m.ListRemotes()
	if err != nil {
		t.Fatalf("ListRemotes failed: %v", err)
	}
	foundSftp := false
	foundCrypt := false
	for _, r := range remotes {
		if r.Name == "my_hetzner" && r.Type == "sftp" {
			foundSftp = true
		}
		if r.Name == "my_hetzner_crypt" && r.Type == "crypt" {
			foundCrypt = true
		}
	}
	if !foundSftp || !foundCrypt {
		t.Fatalf("expected both remotes to be listed, got: %+v", remotes)
	}

	// Test remote connection
	if err := m.TestRemote("my_hetzner"); err != nil {
		t.Fatalf("TestRemote failed: %v", err)
	}
	if err := m.TestRemote("error_remote"); err == nil {
		t.Fatalf("expected error_remote to fail TestRemote")
	}

	// 3. Reject invalid remote name
	if err := m.CreateRemote(CreateRemoteRequest{Name: "bad:name", Type: "sftp"}); err == nil {
		t.Fatalf("expected error for invalid remote name containing colon")
	}

	// 4. Test Transfer Modes and Dry Run on Job
	job := &SyncJob{
		Name:             "test-job",
		SourcePath:       "/mnt/tank/data",
		RemoteCredential: "my_hetzner_crypt",
		RemotePath:       "data",
		Direction:        DirectionPush,
		TransferMode:     ModeCopy,
		Schedule:         "0 2 * * *",
		Enabled:          true,
	}
	if err := m.SaveJob(job); err != nil {
		t.Fatalf("SaveJob failed: %v", err)
	}
	if job.GetTarget() != "my_hetzner_crypt:data" {
		t.Fatalf("expected target 'my_hetzner_crypt:data', got %q", job.GetTarget())
	}
	if job.GetTransferMode() != "COPY" {
		t.Fatalf("expected mode 'COPY', got %q", job.GetTransferMode())
	}

	// Dry run trigger
	if err := m.TriggerJobWithOptions(job.ID, true); err != nil {
		t.Fatalf("TriggerJobWithOptions dry-run failed: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)

	jobs, _ := m.ListJobs()
	for _, j := range jobs {
		if j.ID == job.ID {
			if !strings.Contains(j.LastMessage, "Dry run") {
				t.Fatalf("expected LastMessage to mention Dry run, got %q", j.LastMessage)
			}
			break
		}
	}

	// 5. Test Abort / Cancel running job
	if err := m.TriggerJobWithOptions(job.ID, false); err != nil {
		t.Fatalf("TriggerJob failed: %v", err)
	}
	if err := m.AbortJob(job.ID); err != nil {
		t.Fatalf("AbortJob failed: %v", err)
	}
	if job.Status != StatusFailed || !strings.Contains(job.LastMessage, "Aborted") {
		t.Fatalf("expected aborted job, got status=%s msg=%s", job.Status, job.LastMessage)
	}

	// 6. Test Inline Task-Level Encryption & Filename Encryption
	encJob := &SyncJob{
		ID:                 "job-enc-test",
		Name:               "Inline Encrypted Job",
		SourcePath:         "/mnt/DATA/private",
		RemoteCredential:   "my_hetzner",
		RemotePath:         "backup/private",
		Direction:          DirectionPush,
		TransferMode:       ModeSync,
		EncryptionEnabled:  true,
		EncryptionPassword: "SecretPassphrase123",
		EncryptionSalt:     "SaltVal",
		FilenameEncryption: "off",
		Schedule:           "0 1 * * *",
		Enabled:            true,
	}
	if err := m.SaveJob(encJob); err != nil {
		t.Fatalf("SaveJob for encrypted job failed: %v", err)
	}
	if encJob.GetTarget() != "cs_crypt_job-enc-test:" {
		t.Fatalf("expected encrypted job target 'cs_crypt_job-enc-test:', got %q", encJob.GetTarget())
	}
	if !strings.Contains(encJob.GetDisplayTarget(), "Plain Names") {
		t.Fatalf("expected GetDisplayTarget to contain 'Plain Names', got %q", encJob.GetDisplayTarget())
	}

	// Internal task crypt remotes must not pollute general ListRemotes
	remotesWithEnc, _ := m.ListRemotes()
	for _, r := range remotesWithEnc {
		if strings.HasPrefix(r.Name, "cs_crypt_") {
			t.Fatalf("expected internal cs_crypt_ remote to be excluded from ListRemotes, found: %s", r.Name)
		}
	}

	// Delete job should clean up internal crypt remote
	if err := m.DeleteJob(encJob.ID); err != nil {
		t.Fatalf("DeleteJob failed: %v", err)
	}

	// 6. Delete remote
	if err := m.DeleteRemote("my_hetzner"); err != nil {
		t.Fatalf("DeleteRemote failed: %v", err)
	}
	remotesAfter, _ := m.ListRemotes()
	for _, r := range remotesAfter {
		if r.Name == "my_hetzner" {
			t.Fatalf("expected my_hetzner to be deleted")
		}
	}
}

func TestCloudSync_SftpKnownHostsAndOutputSanitizer(t *testing.T) {
	noticeOnly := `2026/11/16 02:00:04 NOTICE: Hetzner: No host key validation is being performed. Set known_hosts_file (to "none" to silence this notice) or use --sftp-pin-host-key to enable it. See: https://rclone.org/sftp/#host-key-validation`
	if got := summarizeRcloneSuccessOutput(noticeOnly, false); got != "Completed successfully" {
		t.Fatalf("expected 'Completed successfully' when output is only SFTP notice, got %q", got)
	}

	noticeWithStats := noticeOnly + "\n45.2 MiB / 45.2 MiB, 100%, 12 MiB/s, ETA 0s\n"
	if got := summarizeRcloneSuccessOutput(noticeWithStats, false); got != "Completed: 45.2 MiB / 45.2 MiB, 100%, 12 MiB/s, ETA 0s" {
		t.Fatalf("unexpected summary with stats: %q", got)
	}

	tmpFile := t.TempDir() + "/rclone.conf"
	initial := "[Hetzner]\ntype = sftp\nhost = u12345.your-storagebox.de\nuser = u12345\nport = 23\n\n[cs_crypt_1]\ntype = crypt\nremote = Hetzner:backup\n"
	if err := os.WriteFile(tmpFile, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	ensureSftpKnownHostsInConfigFile(tmpFile)
	updatedBytes, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := string(updatedBytes)
	if !strings.Contains(updated, "known_hosts_file = none") {
		t.Fatalf("expected 'known_hosts_file = none' to be injected into [Hetzner] sftp section, got:\n%s", updated)
	}

	// Test error output cleaner suppresses 3000-char help screens
	rawHelpErr := "Usage: rclone copy [flags]\nFlags:\n  --dry-run ...\n  --umask ...\n2026/11/16 12:00:00 NOTICE: Fatal error: unknown flag: --umask\n"
	cleaned := summarizeRcloneErrorOutput(os.ErrInvalid, rawHelpErr)
	if !strings.Contains(cleaned, "unknown flag: --umask") {
		t.Errorf("expected cleaned error to contain actual fatal error, got: %q", cleaned)
	}
	if strings.Contains(cleaned, "Usage:") || strings.Contains(cleaned, "Flags:") {
		t.Errorf("expected cleaned error to strip usage flags, got: %q", cleaned)
	}

	// Test timestamped NOTICE stats line from --stats-one-line --stats-log-level NOTICE
	noticeOneLine := "2026/11/30 03:15:22 NOTICE:    14.500 GiB / 14.500 GiB, 100%, 38.200 MiB/s, ETA 0s (xfr#412/412)\n"
	if got := summarizeRcloneSuccessOutput(noticeOneLine, false); got != "Completed: 14.500 GiB / 14.500 GiB, 100%, 38.200 MiB/s, ETA 0s (xfr#412/412)" {
		t.Fatalf("unexpected one-line NOTICE summary: %q", got)
	}
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	mode := os.Getenv("GO_HELPER_MODE")
	switch mode {
	case "large_stderr":
		// Write >256 KB to stderr (4x the 64 KB pipe buffer) while keeping stdout open and silent.
		// Previously io.MultiReader(stdout, stderr) blocked on stdout and deadlocked the child process on stderr write.
		for i := 1; i <= 3000; i++ {
			fmt.Fprintf(os.Stderr, "2026/11/30 09:00:00 NOTICE:   %d MiB / 3000 MiB, %d%%, 50.0 MiB/s, ETA 10s (xfr#%d/3000)\n", i, (i*100)/3000, i)
		}
		os.Exit(0)
	case "stalled_zero_speed":
		for i := 0; i < 100; i++ {
			fmt.Fprintf(os.Stderr, "2026/11/30 09:00:00 NOTICE:   100 MiB / 500 MiB, 20%%, 0 B/s, ETA -\n")
			time.Sleep(15 * time.Millisecond)
		}
		os.Exit(0)
	}
	os.Exit(0)
}

func TestCloudSync_ExecuteRcloneCmd_LargeStderrAndWatchdog(t *testing.T) {
	m := NewManager(true, "")
	job := &SyncJob{
		ID:     "job-pipe-test",
		Name:   "Hetzner Large Sync",
		Status: StatusRunning,
	}

	// 1. Large stderr stream (>256 KB) must not deadlock and must update live LastMessage
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	cmd1 := exec.CommandContext(ctx1, os.Args[0], "-test.run=TestHelperProcess")
	cmd1.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "GO_HELPER_MODE=large_stderr")

	outStr, stalledReason, err := m.executeRcloneCmd(ctx1, cancel1, job.ID, job, cmd1, false)
	if err != nil {
		t.Fatalf("executeRcloneCmd large_stderr failed: %v", err)
	}
	if stalledReason != "" {
		t.Fatalf("unexpected stalledReason: %q", stalledReason)
	}
	if !strings.HasPrefix(job.LastMessage, "Syncing: 3000 MiB / 3000 MiB, 100%") {
		t.Fatalf("expected live progress LastMessage to reach 100%%, got %q", job.LastMessage)
	}
	summary := summarizeRcloneSuccessOutput(outStr, false)
	if !strings.HasPrefix(summary, "Completed: 3000 MiB / 3000 MiB, 100%") {
		t.Fatalf("expected clean completion summary, got %q", summary)
	}

	// 2. Stalled transfer (0 B/s with identical byte count) must be terminated by watchdog
	origStall := rcloneStallTimeout
	rcloneStallTimeout = 60 * time.Millisecond
	defer func() { rcloneStallTimeout = origStall }()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	cmd2 := exec.CommandContext(ctx2, os.Args[0], "-test.run=TestHelperProcess")
	cmd2.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "GO_HELPER_MODE=stalled_zero_speed")

	_, stalledReason2, _ := m.executeRcloneCmd(ctx2, cancel2, job.ID, job, cmd2, false)
	if !strings.Contains(stalledReason2, "transfer stalled") {
		t.Fatalf("expected watchdog to report stalled transfer, got %q", stalledReason2)
	}
}

func TestCloudSync_DetectPostgresDataDirs(t *testing.T) {
	root := t.TempDir()
	pgDir := filepath.Join(root, "mail-archiver", "postgres")
	otherDir := filepath.Join(root, "mail-archiver", "attachments")
	if err := os.MkdirAll(filepath.Join(pgDir, "base"), 0700); err != nil {
		t.Fatalf("MkdirAll pgDir failed: %v", err)
	}
	if err := os.MkdirAll(otherDir, 0755); err != nil {
		t.Fatalf("MkdirAll otherDir failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pgDir, "PG_VERSION"), []byte("16\n"), 0600); err != nil {
		t.Fatalf("WriteFile PG_VERSION failed: %v", err)
	}

	detected := DetectPostgresDataDirs(root)
	if len(detected) != 1 {
		t.Fatalf("expected 1 detected PostgreSQL directory, got %d (%+v)", len(detected), detected)
	}
	if filepath.Clean(detected[0].Path) != filepath.Clean(pgDir) {
		t.Fatalf("expected detected path %q, got %q", pgDir, detected[0].Path)
	}
	if detected[0].OwnerSpec == "" {
		t.Fatalf("expected non-empty OwnerSpec for detected PostgreSQL directory")
	}
}

func TestCloudSync_CustomRemotePathPreserved(t *testing.T) {
	m := NewManager(true, "")
	job := &SyncJob{
		Name:             "Custom Archive Path",
		SourcePath:       "/mnt/DATA/Fileshare",
		RemoteCredential: "hetzner_sftp",
		RemotePath:       "/backup/HetznerArchiv2026",
		Direction:        DirectionPush,
		Schedule:         "0 2 * * *",
		Enabled:          true,
	}
	if err := m.SaveJob(job); err != nil {
		t.Fatalf("SaveJob failed: %v", err)
	}
	if job.RemotePath != "/backup/HetznerArchiv2026" {
		t.Fatalf("expected custom RemotePath '/backup/HetznerArchiv2026' to be preserved, got %q", job.RemotePath)
	}
}

func TestCloudSync_CryptPassword2_StaleRemoteTarget_And_RestoreDryRun(t *testing.T) {
	// 1. Crypt remote MUST emit password2=<salt>, NOT salt=<salt>
	args, err := buildCreateRemoteArgs(CreateRemoteRequest{
		Name:               "my_crypt",
		Type:               "crypt",
		Remote:             "hetzner:backup",
		Password:           "pw123",
		Salt:               "salt456",
		FilenameEncryption: "standard",
	}, "/etc/nas/rclone.conf")
	if err != nil {
		t.Fatalf("buildCreateRemoteArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "password2=salt456") || strings.Contains(joined, "salt=salt456") {
		t.Fatalf("CRITICAL: crypt remote must use password2= instead of salt=, got args: %s", joined)
	}
	if _, err := buildCreateRemoteArgs(CreateRemoteRequest{Name: "-evil", Type: "sftp", Host: "h"}, ""); err == nil {
		t.Fatal("expected flag-prefixed remote name to be rejected")
	}
	if _, err := buildCreateRemoteArgs(CreateRemoteRequest{Name: "ok", Type: "sftp", Host: "h", Extra: map[string]string{"bad-key": "1"}}, ""); err == nil {
		t.Fatal("expected invalid Extra key to be rejected")
	}

	// 2. Editing RemotePath must immediately update RemoteTarget (no stale RemoteTarget)
	m := NewManager(true, "")
	job := &SyncJob{
		Name:             "Editable Sync",
		SourcePath:       "/mnt/DATA/docs",
		RemoteCredential: "hetzner_storagebox",
		RemotePath:       "/old/path",
		Direction:        DirectionPush,
		Schedule:         "0 2 * * *",
		DryRun:           true,
		Enabled:          true,
	}
	if err := m.SaveJob(job); err != nil {
		t.Fatalf("SaveJob initial failed: %v", err)
	}
	if job.GetTarget() != "hetzner_storagebox:old/path" {
		t.Fatalf("unexpected initial target: %q", job.GetTarget())
	}

	job.RemotePath = "/new/path"
	if err := m.SaveJob(job); err != nil {
		t.Fatalf("SaveJob edit failed: %v", err)
	}
	if job.GetTarget() != "hetzner_storagebox:new/path" {
		t.Fatalf("expected RemoteTarget to update to 'hetzner_storagebox:new/path', got %q", job.GetTarget())
	}

	// 3. EncryptionEnabled without password must fail SaveJob
	if err := m.SaveJob(&SyncJob{
		Name:              "Broken Enc",
		SourcePath:        "/mnt/DATA/docs",
		RemoteCredential:  "hetzner_storagebox",
		RemotePath:        "/enc",
		EncryptionEnabled: true,
		Schedule:          "0 2 * * *",
	}); err == nil {
		t.Fatal("expected SaveJob to reject EncryptionEnabled=true with empty password")
	}

	// 4. 1-Click RestoreJob on a job with DryRun=true must actually restore (not dry-run)
	if err := m.RestoreJob(job.ID); err != nil {
		t.Fatalf("RestoreJob failed: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	jobs, _ := m.ListJobs()
	for _, j := range jobs {
		if j.ID == job.ID {
			if !strings.Contains(j.LastMessage, "Restore completed") {
				t.Fatalf("expected RestoreJob to bypass job.DryRun and complete restore, got: %q", j.LastMessage)
			}
		}
	}

	// 5. findShareUserInConfigs reads nas-shares.conf
	nasConf := filepath.Join(t.TempDir(), "nas-shares.conf")
	if err := os.WriteFile(nasConf, []byte("[Docs]\n  path = /mnt/DATA/docs\n  valid users = niklas\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if u := findShareUserInConfigs("/mnt/DATA/docs/sub", []string{nasConf}); u != "niklas" {
		t.Fatalf("expected findShareUserInConfigs to return 'niklas', got %q", u)
	}
}

func TestParseRcloneTransferLine(t *testing.T) {
	cases := []struct {
		line       string
		wantOK     bool
		wantPath   string
		wantAction string
		wantTime   string
	}{
		{
			line:       "2026/12/07 09:24:23 INFO  : Backups/vm-101/disk0.raw: Copied (replaced existing)",
			wantOK:     true,
			wantPath:   "Backups/vm-101/disk0.raw",
			wantAction: "Copied (replaced existing)",
			wantTime:   "09:24:23",
		},
		{
			line:       "2026/12/07 09:24:25 INFO  : Docs/new:file.pdf: Copied (new)",
			wantOK:     true,
			wantPath:   "Docs/new:file.pdf",
			wantAction: "Copied (new)",
			wantTime:   "09:24:25",
		},
		{
			line:       "2026/12/07 09:24:25 INFO  : META/SYSTEM_INFO-100%.bin: Copied (replaced existing)",
			wantOK:     true,
			wantPath:   "META/SYSTEM_INFO-100%.bin",
			wantAction: "Copied (replaced existing)",
			wantTime:   "09:24:25",
		},
		{
			line:       "2026/12/07 09:24:26 INFO  : old/temp.bin: Deleted",
			wantOK:     true,
			wantPath:   "old/temp.bin",
			wantAction: "Deleted",
			wantTime:   "09:24:26",
		},
		{
			line:       "2026/12/07 09:24:27 NOTICE: big.img: Skipped copy as --dry-run is set (size 17.2Gi)",
			wantOK:     true,
			wantPath:   "big.img",
			wantAction: "Skipped copy as --dry-run is set (size 17.2Gi)",
			wantTime:   "09:24:27",
		},
		{
			line:   "2026/12/07 09:24:28 INFO  : There was nothing to transfer",
			wantOK: false,
		},
		{
			line:   "2026/12/07 09:24:28 NOTICE: Transferred:   17.234 GiB / 17.234 GiB, 100%, 219.958 KiB/s, ETA 0s",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		got, ok := parseRcloneTransferLine(tc.line)
		if ok != tc.wantOK {
			t.Fatalf("parseRcloneTransferLine(%q) ok=%v, want %v (got=%+v)", tc.line, ok, tc.wantOK, got)
		}
		if ok {
			if got.Path != tc.wantPath || got.Action != tc.wantAction || got.Time != tc.wantTime {
				t.Fatalf("parseRcloneTransferLine(%q) = %+v, want path=%q action=%q time=%q", tc.line, got, tc.wantPath, tc.wantAction, tc.wantTime)
			}
		}
	}
}

func TestResolveZfsSnapshotTargets_NestedDatasetsAndSubpath(t *testing.T) {
	rawZfsList := strings.Join([]string{
		"DATA\t/mnt/DATA",
		"DATA/Backup\t/mnt/DATA/Backup",
		"DATA/Fileshare\t/mnt/DATA/Fileshare",
		"DATA/Fileshare/Milena\t/mnt/DATA/Fileshare/Milena",
		"DATA/legacy\tlegacy",
		"MEDIA-12TB\t/mnt/MEDIA-12TB",
	}, "\n")

	datasets := parseZfsDatasetList(rawZfsList)
	if len(datasets) != 5 {
		t.Fatalf("expected 5 valid mounted datasets (skipping legacy), got %d", len(datasets))
	}

	// 1. Syncing pool root /mnt/DATA must resolve owner DATA and sorted parent->child nested datasets
	owner, rel, children, err := resolveZfsSnapshotTargets(datasets, "/mnt/DATA")
	if err != nil {
		t.Fatalf("resolveZfsSnapshotTargets(/mnt/DATA) failed: %v", err)
	}
	if owner.Name != "DATA" || rel != "" {
		t.Fatalf("unexpected owner/rel for /mnt/DATA: owner=%+v rel=%q", owner, rel)
	}
	if len(children) != 3 || children[0].Name != "DATA/Backup" || children[1].Name != "DATA/Fileshare" || children[2].Name != "DATA/Fileshare/Milena" {
		t.Fatalf("expected shallow-to-deep child datasets, got %+v", children)
	}

	// 2. Syncing a subfolder /mnt/DATA/Fileshare/Docs inside child dataset DATA/Fileshare
	owner2, rel2, children2, err := resolveZfsSnapshotTargets(datasets, "/mnt/DATA/Fileshare/Docs")
	if err != nil {
		t.Fatalf("resolveZfsSnapshotTargets(subfolder) failed: %v", err)
	}
	if owner2.Name != "DATA/Fileshare" || rel2 != "Docs" || len(children2) != 0 {
		t.Fatalf("unexpected subfolder resolution: owner=%+v rel=%q children=%+v", owner2, rel2, children2)
	}

	// 3. Path outside any ZFS dataset must fail cleanly
	if _, _, _, err := resolveZfsSnapshotTargets(datasets, "/etc/nas"); err == nil {
		t.Fatal("expected error for non-ZFS path /etc/nas")
	}
}

func TestCloudSyncExcludePatternsAndSnapshotSkipping(t *testing.T) {
	got := ParseExcludePatterns("replica/**\n*.tmp, replica/**\n--exec=bad\n .DS_Store ")
	want := []string{"replica/**", "*.tmp", ".DS_Store"}
	if len(got) != len(want) {
		t.Fatalf("ParseExcludePatterns mismatch: got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ParseExcludePatterns[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	if !isChildPathExcluded("replica", got) {
		t.Fatal("expected 'replica' child dataset to be excluded by 'replica/**'")
	}
	if !isChildPathExcluded("replica/SSD-MIRROR/paperless-ngx", got) {
		t.Fatal("expected nested 'replica/SSD-MIRROR/paperless-ngx' to be excluded by 'replica/**'")
	}
	if isChildPathExcluded("Fileshare/Milena", got) {
		t.Fatal("unrelated child dataset 'Fileshare/Milena' must not be excluded")
	}
}








