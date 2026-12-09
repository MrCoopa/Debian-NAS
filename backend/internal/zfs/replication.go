package zfs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"debian-nas/internal/cronutil"
	"debian-nas/internal/validate"
)

const (
	defaultReplicationTasksPath = "/etc/nas/replication_tasks.json"
	defaultReplicationSSHKey    = "/etc/nas/replication_id_ed25519"
)

var (
	replHostRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.:_-]{0,253}$`)
	replUserRegex = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// ReplicationTask models a TrueNAS-style ZFS send/receive replication job (Local pool or SSH remote).
type ReplicationTask struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	SourceDataset   string    `json:"source_dataset"`
	TargetDataset   string    `json:"target_dataset"`
	Transport       string    `json:"transport"`                  // "LOCAL" or "SSH"
	SSHHost         string    `json:"ssh_host,omitempty"`
	SSHPort         int       `json:"ssh_port,omitempty"`         // default 22
	SSHUser         string    `json:"ssh_user,omitempty"`         // default root
	SSHKeyPath      string    `json:"ssh_key_path,omitempty"`
	Recursive       bool      `json:"recursive"`
	Compressed      bool      `json:"compressed"`                 // zfs send -c (send compressed blocks as-is)
	RawSend         bool      `json:"raw_send,omitempty"`         // zfs send -w (native encrypted datasets)
	Schedule        string    `json:"schedule"`                   // 5-field cron
	FrequencyText   string    `json:"frequency_text,omitempty"`
	NextRunText     string    `json:"next_run_text,omitempty"`
	LastRunText     string    `json:"last_run_text,omitempty"`
	Enabled         bool      `json:"enabled"`
	State           string    `json:"state"`                      // IDLE, RUNNING, COMPLETED, FAILED
	LastRun         time.Time `json:"last_run"`
	LastSnapshot    string    `json:"last_snapshot,omitempty"`    // e.g. DATA/Fileshare@repl-abc-17000000
	LastBytes       uint64    `json:"last_bytes,omitempty"`
	LastMessage     string    `json:"last_message,omitempty"`
}

func generateReplID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("repl_%d", time.Now().UnixNano())
	}
	return "repl_" + hex.EncodeToString(b)
}

func cloneReplicationTask(t *ReplicationTask) *ReplicationTask {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func (t *ReplicationTask) GetStateClass() string {
	switch strings.ToUpper(strings.TrimSpace(t.State)) {
	case "RUNNING":
		return "running"
	case "FAILED", "ERROR":
		return "failed"
	case "COMPLETED", "SUCCESS":
		return "completed"
	default:
		return "idle"
	}
}

func (t *ReplicationTask) GetStateLabel() string {
	switch strings.ToUpper(strings.TrimSpace(t.State)) {
	case "RUNNING":
		return "Replicating"
	case "FAILED", "ERROR":
		return "Failed"
	case "COMPLETED", "SUCCESS":
		return "Completed"
	default:
		return "Idle"
	}
}

func (t *ReplicationTask) GetFrequency() string {
	if strings.TrimSpace(t.FrequencyText) != "" {
		return t.FrequencyText
	}
	return cronutil.FormatFrequency(t.Schedule, "Every day")
}

func (t *ReplicationTask) GetNextRun() string {
	if !t.Enabled {
		return "Disabled"
	}
	now := time.Now()
	next := cronutil.NextRun(t.Schedule, now)
	if !next.IsZero() {
		return cronutil.FormatRelativeFuture(next.Sub(now))
	}
	if strings.TrimSpace(t.NextRunText) != "" {
		return t.NextRunText
	}
	return "Scheduled"
}

func (t *ReplicationTask) GetLastRun() string {
	if !t.LastRun.IsZero() {
		return cronutil.FormatRelativePast(time.Since(t.LastRun))
	}
	if strings.TrimSpace(t.LastRunText) != "" {
		return t.LastRunText
	}
	return "Never"
}

func normalizeReplicationTask(in ReplicationTask) (ReplicationTask, error) {
	out := in
	out.Name = strings.TrimSpace(out.Name)
	out.SourceDataset = strings.TrimSpace(out.SourceDataset)
	out.TargetDataset = strings.TrimSpace(out.TargetDataset)
	if out.Name == "" {
		out.Name = out.SourceDataset + " -> " + out.TargetDataset
	}
	if err := validate.DatasetName(out.SourceDataset); err != nil {
		return out, fmt.Errorf("invalid source dataset: %w", err)
	}
	if err := validate.DatasetName(out.TargetDataset); err != nil {
		return out, fmt.Errorf("invalid target dataset: %w", err)
	}

	out.Transport = strings.ToUpper(strings.TrimSpace(out.Transport))
	if out.Transport == "" {
		if strings.TrimSpace(out.SSHHost) != "" {
			out.Transport = "SSH"
		} else {
			out.Transport = "LOCAL"
		}
	}
	if out.Transport == "LOCAL" && out.SourceDataset == out.TargetDataset {
		return out, fmt.Errorf("source and target dataset cannot be identical for local replication")
	}
	if out.Transport == "LOCAL" && !strings.Contains(out.TargetDataset, "/") {
		srcParts := strings.Split(out.SourceDataset, "/")
		leaf := srcParts[len(srcParts)-1]
		return out, fmt.Errorf("target dataset '%s' is a ZFS pool root; specify a child dataset such as '%s/replica/%s'", out.TargetDataset, out.TargetDataset, leaf)
	}
	if out.Transport != "LOCAL" && out.Transport != "SSH" {
		return out, fmt.Errorf("invalid replication transport '%s' (allowed: LOCAL, SSH)", in.Transport)
	}

	if out.Transport == "SSH" {
		out.SSHHost = strings.TrimSpace(out.SSHHost)
		if !replHostRegex.MatchString(out.SSHHost) {
			return out, fmt.Errorf("invalid SSH target host '%s'", out.SSHHost)
		}
		if out.SSHPort == 0 {
			out.SSHPort = 22
		}
		if out.SSHPort < 1 || out.SSHPort > 65535 {
			return out, fmt.Errorf("invalid SSH port %d (must be 1-65535)", out.SSHPort)
		}
		out.SSHUser = strings.TrimSpace(out.SSHUser)
		if out.SSHUser == "" {
			out.SSHUser = "root"
		}
		if !replUserRegex.MatchString(out.SSHUser) {
			return out, fmt.Errorf("invalid SSH username '%s'", out.SSHUser)
		}
		out.SSHKeyPath = strings.TrimSpace(out.SSHKeyPath)
		if out.SSHKeyPath != "" {
			if strings.ContainsAny(out.SSHKeyPath, "\n\r\x00") || strings.Contains(out.SSHKeyPath, "..") || !strings.HasPrefix(out.SSHKeyPath, "/") {
				return out, fmt.Errorf("invalid SSH key path '%s'", out.SSHKeyPath)
			}
		}
	} else {
		out.SSHHost = ""
		out.SSHPort = 0
		out.SSHUser = ""
	}

	out.Schedule = cronutil.NormalizeLegacySchedule(strings.TrimSpace(out.Schedule))
	if out.Schedule == "" {
		out.Schedule = "0 3 * * *"
	}
	if err := cronutil.Validate(out.Schedule); err != nil {
		return out, fmt.Errorf("invalid replication cron schedule: %w", err)
	}
	if out.State == "" {
		out.State = "IDLE"
	}
	return out, nil
}

func (m *Manager) initReplicationTasksLocked() {
	if m.replTasks == nil {
		m.replTasks = make(map[string]*ReplicationTask)
	}
	if m.replConfigPath == "" {
		m.replConfigPath = defaultReplicationTasksPath
	}
	if m.mockMode {
		m.replTasks["repl_mock1"] = &ReplicationTask{
			ID:            "repl_mock1",
			Name:          "DATA/Fileshare -> MEDIA-12TB Replica",
			SourceDataset: "DATA/Fileshare",
			TargetDataset: "MEDIA-12TB/replica/Fileshare",
			Transport:     "LOCAL",
			Recursive:     true,
			Compressed:    true,
			Schedule:      "30 3 * * *",
			FrequencyText: "Daily at 03:30 AM",
			Enabled:       true,
			State:         "COMPLETED",
			LastRun:       time.Now().Add(-6 * time.Hour),
			LastSnapshot:  "DATA/Fileshare@repl-repl_mock1-1796540000",
			LastBytes:     412 * 1024 * 1024,
			LastMessage:   "Incremental replication OK (412 MiB sent)",
		}
		return
	}

	data, err := os.ReadFile(m.replConfigPath)
	if err != nil {
		return
	}
	var list []*ReplicationTask
	if json.Unmarshal(data, &list) == nil {
		for _, t := range list {
			if t == nil || t.ID == "" {
				continue
			}
			if t.State == "RUNNING" {
				t.State = "FAILED"
				t.LastMessage = "Interrupted by daemon restart"
			}
			m.replTasks[t.ID] = t
		}
	}
}

func (m *Manager) saveReplicationTasksConfigLocked() {
	if m.mockMode || m.replConfigPath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.replConfigPath), 0700)
	var list []*ReplicationTask
	for _, t := range m.replTasks {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmp := m.replConfigPath + ".tmp"
	if os.WriteFile(tmp, b, 0600) == nil {
		_ = os.Rename(tmp, m.replConfigPath)
	}
}

func (m *Manager) ListReplicationTasks() []*ReplicationTask {
	m.replMu.RLock()
	defer m.replMu.RUnlock()
	var list []*ReplicationTask
	for _, t := range m.replTasks {
		if t == nil {
			continue
		}
		list = append(list, cloneReplicationTask(t))
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func (m *Manager) SaveReplicationTask(in *ReplicationTask) (*ReplicationTask, error) {
	if in == nil {
		return nil, fmt.Errorf("nil replication task")
	}
	norm, err := normalizeReplicationTask(*in)
	if err != nil {
		return nil, err
	}

	m.replMu.Lock()
	defer m.replMu.Unlock()
	if m.replTasks == nil {
		m.replTasks = make(map[string]*ReplicationTask)
	}
	if norm.ID == "" {
		norm.ID = generateReplID()
	} else if existing, ok := m.replTasks[norm.ID]; ok && existing != nil {
		norm.State = existing.State
		norm.LastRun = existing.LastRun
		norm.LastRunText = existing.LastRunText
		if existing.SourceDataset == norm.SourceDataset && existing.TargetDataset == norm.TargetDataset && existing.Transport == norm.Transport {
			norm.LastSnapshot = existing.LastSnapshot
		}
		norm.LastBytes = existing.LastBytes
		if norm.LastMessage == "" {
			norm.LastMessage = existing.LastMessage
		}
	}
	cp := norm
	m.replTasks[cp.ID] = &cp
	m.saveReplicationTasksConfigLocked()
	return cloneReplicationTask(&cp), nil
}

func (m *Manager) ToggleReplicationTask(id string) (*ReplicationTask, error) {
	m.replMu.Lock()
	defer m.replMu.Unlock()
	t, ok := m.replTasks[strings.TrimSpace(id)]
	if !ok || t == nil {
		return nil, fmt.Errorf("replication task '%s' not found", id)
	}
	t.Enabled = !t.Enabled
	m.saveReplicationTasksConfigLocked()
	return cloneReplicationTask(t), nil
}

func (m *Manager) DeleteReplicationTask(id string) error {
	m.replMu.Lock()
	defer m.replMu.Unlock()
	if _, ok := m.replTasks[strings.TrimSpace(id)]; !ok {
		return fmt.Errorf("replication task '%s' not found", id)
	}
	delete(m.replTasks, strings.TrimSpace(id))
	m.saveReplicationTasksConfigLocked()
	return nil
}

// GetOrGenerateReplicationSSHKey ensures an Ed25519 SSH keypair exists for SSH ZFS replication and returns the public key.
func (m *Manager) GetOrGenerateReplicationSSHKey() (string, error) {
	if m.mockMode || runtime.GOOS != "linux" {
		return "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDebianNASMockReplicationKey000000000000 nasd-replication", nil
	}
	pubPath := defaultReplicationSSHKey + ".pub"
	if data, err := os.ReadFile(pubPath); err == nil && strings.TrimSpace(string(data)) != "" {
		return strings.TrimSpace(string(data)), nil
	}
	_ = os.MkdirAll(filepath.Dir(defaultReplicationSSHKey), 0700)
	_ = os.Remove(defaultReplicationSSHKey)
	_ = os.Remove(pubPath)
	out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-C", "debian-nas-zfs-replication", "-f", defaultReplicationSSHKey).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("ssh-keygen failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	pub, rErr := os.ReadFile(pubPath)
	if rErr != nil {
		return "", rErr
	}
	return strings.TrimSpace(string(pub)), nil
}

type byteCountWriter struct {
	mu       sync.Mutex
	bytes    uint64
	onUpdate func(uint64)
	lastEmit time.Time
}

func (w *byteCountWriter) Write(p []byte) (int, error) {
	n := len(p)
	w.mu.Lock()
	w.bytes += uint64(n)
	total := w.bytes
	shouldEmit := w.onUpdate != nil && time.Since(w.lastEmit) >= 2*time.Second
	if shouldEmit {
		w.lastEmit = time.Now()
	}
	w.mu.Unlock()
	if shouldEmit {
		w.onUpdate(total)
	}
	return n, nil
}

func buildReplicationSnapTag(taskID string, now time.Time) string {
	cleanID := strings.TrimPrefix(strings.TrimSpace(taskID), "repl_")
	var sb strings.Builder
	for _, r := range cleanID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			sb.WriteRune(r)
		}
	}
	idPart := sb.String()
	if idPart == "" {
		return fmt.Sprintf("repl-%d", now.UnixNano())
	}
	return fmt.Sprintf("repl-%s-%d", idPart, now.Unix())
}

func buildZfsSendArgs(task ReplicationTask, baseSnap, newSnap string) []string {
	args := []string{"send"}
	if task.Recursive {
		args = append(args, "-R")
	}
	if task.Compressed {
		args = append(args, "-c")
	}
	if task.RawSend {
		args = append(args, "-w")
	}
	if baseSnap != "" {
		args = append(args, "-i", baseSnap)
	}
	args = append(args, newSnap)
	return args
}

func buildZfsReceiveArgs(task ReplicationTask) []string {
	args := []string{"receive", "-F"}
	if task.Transport == "SSH" {
		args = append(args, "-u")
		return append(args, task.TargetDataset)
	}
	// For LOCAL replication, keep the replicated dataset mounted (omit -u) and exclude source mountpoint when sending -R
	// so the target inherits the destination pool's mount path instead of colliding with the live source dataset.
	if task.Recursive {
		args = append(args, "-x", "mountpoint")
	}
	return append(args, task.TargetDataset)
}

func ensureLocalTargetParent(targetDataset string) error {
	if !strings.Contains(targetDataset, "/") {
		return fmt.Errorf("target dataset '%s' is a ZFS pool root; edit the task and use a child dataset such as '%s/replica'", targetDataset, targetDataset)
	}
	pool := strings.SplitN(targetDataset, "/", 2)[0]
	if _, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-o", "name", pool); err != nil {
		return fmt.Errorf("target ZFS pool '%s' not found (is the pool imported?)", pool)
	}
	idx := strings.LastIndex(targetDataset, "/")
	if idx <= 0 {
		return nil
	}
	parent := targetDataset[:idx]
	if parent == pool {
		return nil
	}
	if _, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-o", "name", parent); err != nil {
		if out, cErr := runCommand(defaultZfsTimeout, "zfs", "create", "-p", parent); cErr != nil {
			return fmt.Errorf("failed creating target parent dataset '%s': %v (%s)", parent, cErr, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func isReplicationBusyError(errStr string) bool {
	lower := strings.ToLower(errStr)
	return strings.Contains(lower, "target is busy") ||
		strings.Contains(lower, "dataset is busy") ||
		strings.Contains(lower, "pool or dataset is busy") ||
		strings.Contains(lower, "cannot unmount")
}

func collectSourceMountpoints(sourceDataset string, recursive bool) map[string]bool {
	srcMPs := make(map[string]bool)
	args := []string{"list", "-H"}
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, "-t", "filesystem", "-o", "mountpoint", sourceDataset)
	out, err := runCommandOutput(fastZfsTimeout, "zfs", args...)
	if err != nil {
		return srcMPs
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		mp := strings.TrimSpace(line)
		if mp != "" && mp != "none" && mp != "legacy" && mp != "-" {
			srcMPs[mp] = true
		}
	}
	return srcMPs
}

// sanitizeLocalTargetMountpoints repairs any existing local target dataset (root or child) whose
// mountpoint still collides with a live source dataset mountpoint (e.g. from older replications).
func sanitizeLocalTargetMountpoints(sourceDataset, targetDataset string, recursive bool) map[string]bool {
	srcMPs := collectSourceMountpoints(sourceDataset, recursive)
	if len(srcMPs) == 0 {
		return srcMPs
	}
	args := []string{"list", "-H"}
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, "-t", "filesystem", "-o", "name,mountpoint", targetDataset)
	out, err := runCommandOutput(fastZfsTimeout, "zfs", args...)
	if err != nil {
		return srcMPs
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) < 2 {
			continue
		}
		dsName, mp := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		if dsName != "" && srcMPs[mp] {
			_, _ = runCommand(defaultZfsTimeout, "zfs", "inherit", "mountpoint", dsName)
		}
	}
	return srcMPs
}

func filterNonCollidingTargetMounts(mounts []zfsMountEntry, srcMPs map[string]bool) []zfsMountEntry {
	var safe []zfsMountEntry
	for _, entry := range mounts {
		if entry.mountpoint != "" && srcMPs[entry.mountpoint] {
			continue
		}
		safe = append(safe, entry)
	}
	return safe
}

func releaseLocalReplicationTargetMounts(targetDataset string, srcMPs map[string]bool, forceKill bool) bool {
	mounts := filterNonCollidingTargetMounts(collectTargetMounts(targetDataset), srcMPs)
	if len(mounts) == 0 {
		return false
	}
	nfsUnexported := false
	fuserPath, _ := exec.LookPath("fuser")
	releaseMountsWithOps(mounts, forceKill, mountReleaseOps{
		run:         runCommand,
		isMounted:   isPathMounted,
		termHolders: terminateMountHolders,
		fuserPath:   fuserPath,
		closeSamba:  closeSambaSharesForMountpoints,
		unexportNFS: func(run func(time.Duration, string, ...string) ([]byte, error), m []zfsMountEntry) bool {
			if unexportNFSForMounts(run, m) {
				nfsUnexported = true
				return true
			}
			return false
		},
	})
	return nfsUnexported
}

func ensureLocalTargetMounted(sourceDataset, targetDataset string, recursive bool) {
	srcMPs := sanitizeLocalTargetMountpoints(sourceDataset, targetDataset, recursive)

	listArgs := []string{"list", "-H"}
	if recursive {
		listArgs = append(listArgs, "-r")
	}
	listArgs = append(listArgs, "-t", "filesystem", "-o", "name,mounted,canmount,mountpoint", targetDataset)
	out, err := runCommandOutput(fastZfsTimeout, "zfs", listArgs...)
	if err != nil {
		return
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) < 4 {
			continue
		}
		dsName, mounted, canmount, mp := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1]), strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3])
		if dsName == "" || mounted == "yes" || canmount == "off" || mp == "none" || mp == "legacy" || srcMPs[mp] {
			continue
		}
		_, _ = runCommand(defaultZfsTimeout, "zfs", "mount", dsName)
	}
}

func runReplicationStream(taskSnap ReplicationTask, baseSnap, newSnap string, onBytes func(uint64)) (uint64, string, error) {
	sendArgs := buildZfsSendArgs(taskSnap, baseSnap, newSnap)
	sendCmd := exec.Command("zfs", sendArgs...)

	recvArgs := buildZfsReceiveArgs(taskSnap)
	var recvCmd *exec.Cmd
	if taskSnap.Transport == "LOCAL" {
		recvCmd = exec.Command("zfs", recvArgs...)
	} else {
		keyPath := taskSnap.SSHKeyPath
		if keyPath == "" {
			keyPath = defaultReplicationSSHKey
		}
		sshArgs := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10", "-p", fmt.Sprintf("%d", taskSnap.SSHPort)}
		if _, stErr := os.Stat(keyPath); stErr == nil {
			sshArgs = append(sshArgs, "-i", keyPath)
		}
		sshArgs = append(sshArgs, fmt.Sprintf("%s@%s", taskSnap.SSHUser, taskSnap.SSHHost), "zfs")
		sshArgs = append(sshArgs, recvArgs...)
		recvCmd = exec.Command("ssh", sshArgs...)
	}

	sendStdout, err := sendCmd.StdoutPipe()
	if err != nil {
		return 0, "Failed opening zfs send pipe: " + err.Error(), err
	}
	var sendStderr strings.Builder
	sendCmd.Stderr = &sendStderr

	recvStdin, err := recvCmd.StdinPipe()
	if err != nil {
		return 0, "Failed opening zfs receive stdin: " + err.Error(), err
	}
	var recvStderr strings.Builder
	recvCmd.Stderr = &recvStderr

	if err := sendCmd.Start(); err != nil {
		return 0, "Failed starting zfs send: " + err.Error(), err
	}
	if err := recvCmd.Start(); err != nil {
		_ = sendCmd.Process.Kill()
		_ = sendCmd.Wait()
		return 0, "Failed starting zfs receive target: " + err.Error(), err
	}

	counter := &byteCountWriter{onUpdate: onBytes}
	_, copyErr := io.Copy(io.MultiWriter(recvStdin, counter), sendStdout)
	_ = recvStdin.Close()
	if copyErr != nil {
		// If zfs receive exited early (e.g. broken pipe), close the read end of zfs send's
		// stdout pipe and terminate zfs send so it cannot deadlock forever writing into a
		// full kernel pipe buffer while sendCmd.Wait() waits for it to exit.
		_ = sendStdout.Close()
		if sendCmd.Process != nil {
			_ = sendCmd.Process.Kill()
		}
	}
	sendWaitErr := sendCmd.Wait()
	recvWaitErr := recvCmd.Wait()

	if copyErr != nil || sendWaitErr != nil || recvWaitErr != nil {
		errParts := []string{}
		if recvMsg := strings.TrimSpace(recvStderr.String()); recvMsg != "" {
			errParts = append(errParts, "receive: "+recvMsg)
		} else if recvWaitErr != nil {
			errParts = append(errParts, "receive: "+recvWaitErr.Error())
		}
		if sendMsg := strings.TrimSpace(sendStderr.String()); sendMsg != "" {
			errParts = append(errParts, "send: "+sendMsg)
		} else if sendWaitErr != nil && recvWaitErr == nil {
			errParts = append(errParts, "send: "+sendWaitErr.Error())
		}
		if len(errParts) == 0 && copyErr != nil {
			errParts = append(errParts, copyErr.Error())
		}
		errJoined := strings.Join(errParts, " | ")
		return counter.bytes, errJoined, fmt.Errorf("%s", errJoined)
	}
	return counter.bytes, "", nil
}

func (m *Manager) RunReplicationTask(id string) error {
	m.replMu.Lock()
	t, ok := m.replTasks[strings.TrimSpace(id)]
	if !ok || t == nil {
		m.replMu.Unlock()
		return fmt.Errorf("replication task '%s' not found", id)
	}
	if strings.ToUpper(t.State) == "RUNNING" {
		m.replMu.Unlock()
		return fmt.Errorf("replication task '%s' is already running", t.Name)
	}
	t.State = "RUNNING"
	t.LastMessage = "Creating replication snapshot..."
	t.LastRun = time.Now()
	taskSnap := *t
	m.saveReplicationTasksConfigLocked()
	cb := m.onTaskEvent
	m.replMu.Unlock()

	if cb != nil {
		cb(taskSnap.ID, taskSnap.Name, "RUNNING", taskSnap.LastMessage)
	}

	go func() {
		if m.mockMode || runtime.GOOS != "linux" {
			time.Sleep(800 * time.Millisecond)
			snapName := fmt.Sprintf("%s@%s", taskSnap.SourceDataset, buildReplicationSnapTag(taskSnap.ID, time.Now()))
			m.replMu.Lock()
			if cur, ok := m.replTasks[taskSnap.ID]; ok {
				cur.State = "COMPLETED"
				cur.LastRun = time.Now()
				cur.LastSnapshot = snapName
				cur.LastBytes = 128 * 1024 * 1024
				cur.LastMessage = fmt.Sprintf("Replicated %s -> %s (128 MiB)", snapName, cur.TargetDataset)
				m.saveReplicationTasksConfigLocked()
				if cb != nil {
					cb(cur.ID, cur.Name, "COMPLETED", cur.LastMessage)
				}
			}
			m.replMu.Unlock()
			return
		}

		finishErr := func(errMsg string) {
			m.replMu.Lock()
			if cur, ok := m.replTasks[taskSnap.ID]; ok {
				cur.State = "FAILED"
				cur.LastRun = time.Now()
				cur.LastMessage = errMsg
				m.saveReplicationTasksConfigLocked()
				if cb != nil {
					cb(cur.ID, cur.Name, "FAILED", errMsg)
				}
			}
			m.replMu.Unlock()
		}

		if taskSnap.Transport == "LOCAL" {
			if err := ensureLocalTargetParent(taskSnap.TargetDataset); err != nil {
				finishErr(err.Error())
				return
			}
		}

		snapTag := buildReplicationSnapTag(taskSnap.ID, time.Now())
		newSnap := taskSnap.SourceDataset + "@" + snapTag
		snapArgs := []string{"snapshot"}
		if taskSnap.Recursive {
			snapArgs = append(snapArgs, "-r")
		}
		snapArgs = append(snapArgs, newSnap)
		if out, err := runCommand(longZfsTimeout, "zfs", snapArgs...); err != nil {
			finishErr(fmt.Sprintf("Snapshot creation failed: %v (%s)", err, strings.TrimSpace(string(out))))
			return
		}

		// Determine if common base snapshot exists on BOTH source and target for incremental send
		baseSnap := ""
		if taskSnap.LastSnapshot != "" && strings.Contains(taskSnap.LastSnapshot, "@") {
			localExists := false
			if lOut, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-t", "snapshot", "-o", "name", taskSnap.LastSnapshot); err == nil && strings.TrimSpace(string(lOut)) == taskSnap.LastSnapshot {
				localExists = true
			}
			if localExists {
				shortTag := taskSnap.LastSnapshot[strings.Index(taskSnap.LastSnapshot, "@"):]
				targetBase := taskSnap.TargetDataset + shortTag
				if taskSnap.Transport == "LOCAL" {
					if rOut, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-t", "snapshot", "-o", "name", targetBase); err == nil && strings.TrimSpace(string(rOut)) == targetBase {
						baseSnap = taskSnap.LastSnapshot
					}
				} else {
					keyPath := taskSnap.SSHKeyPath
					if keyPath == "" {
						keyPath = defaultReplicationSSHKey
					}
					sshArgs := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10", "-p", fmt.Sprintf("%d", taskSnap.SSHPort)}
					if _, stErr := os.Stat(keyPath); stErr == nil {
						sshArgs = append(sshArgs, "-i", keyPath)
					}
					sshArgs = append(sshArgs, fmt.Sprintf("%s@%s", taskSnap.SSHUser, taskSnap.SSHHost), "zfs", "list", "-H", "-t", "snapshot", "-o", "name", targetBase)
					if rOut, err := runCommandOutput(defaultZfsTimeout, "ssh", sshArgs...); err == nil && strings.TrimSpace(string(rOut)) == targetBase {
						baseSnap = taskSnap.LastSnapshot
					}
				}
			}
		}

		var srcMPs map[string]bool
		if taskSnap.Transport == "LOCAL" {
			srcMPs = sanitizeLocalTargetMountpoints(taskSnap.SourceDataset, taskSnap.TargetDataset, taskSnap.Recursive)
		}

		onBytes := func(b uint64) {
			m.replMu.Lock()
			if cur, ok := m.replTasks[taskSnap.ID]; ok && cur.State == "RUNNING" {
				cur.LastBytes = b
				cur.LastMessage = fmt.Sprintf("Replicating: %.1f MiB sent...", float64(b)/(1024*1024))
			}
			m.replMu.Unlock()
		}

		sentBytes, errMsg, streamErr := runReplicationStream(taskSnap, baseSnap, newSnap, onBytes)
		nfsUnexported := false
		if streamErr != nil && taskSnap.Transport == "LOCAL" && isReplicationBusyError(errMsg) {
			// Attempt 1: gracefully unmount target replica datasets deepest-first (excluding any source mountpoints).
			if releaseLocalReplicationTargetMounts(taskSnap.TargetDataset, srcMPs, false) {
				nfsUnexported = true
			}
			sentBytes, errMsg, streamErr = runReplicationStream(taskSnap, baseSnap, newSnap, onBytes)
			if streamErr != nil && isReplicationBusyError(errMsg) {
				// Attempt 2: release busy SMB/NFS handles strictly on the replica target mountpoints and retry once.
				if releaseLocalReplicationTargetMounts(taskSnap.TargetDataset, srcMPs, true) {
					nfsUnexported = true
				}
				sentBytes, errMsg, streamErr = runReplicationStream(taskSnap, baseSnap, newSnap, onBytes)
			}
		}

		if taskSnap.Transport == "LOCAL" {
			ensureLocalTargetMounted(taskSnap.SourceDataset, taskSnap.TargetDataset, taskSnap.Recursive)
			if nfsUnexported {
				_, _ = runCommand(defaultZfsTimeout, "exportfs", "-ra")
			}
		}

		if streamErr != nil {
			// Destroy unused failed snapshot cleanly
			destArgs := []string{"destroy"}
			if taskSnap.Recursive {
				destArgs = append(destArgs, "-r")
			}
			destArgs = append(destArgs, newSnap)
			_, _ = runCommand(defaultZfsTimeout, "zfs", destArgs...)
			if isReplicationBusyError(errMsg) {
				errMsg += " — Target dataset is in use/mounted; close open shares/shells or replicate to a new child dataset (e.g. pool/replica/name)"
			}
			finishErr("Replication failed: " + errMsg)
			return
		}

		// Clean up the previous base snapshot locally if this was incremental (avoid unbounded accumulation while keeping latest anchor)
		if baseSnap != "" && baseSnap != newSnap {
			oldArgs := []string{"destroy"}
			if taskSnap.Recursive {
				oldArgs = append(oldArgs, "-r")
			}
			oldArgs = append(oldArgs, baseSnap)
			_, _ = runCommand(defaultZfsTimeout, "zfs", oldArgs...)
		}

		modeLabel := "Full initial"
		if baseSnap != "" {
			modeLabel = "Incremental"
		}
		totalMiB := float64(sentBytes) / (1024 * 1024)
		m.replMu.Lock()
		if cur, ok := m.replTasks[taskSnap.ID]; ok {
			cur.State = "COMPLETED"
			cur.LastRun = time.Now()
			cur.LastSnapshot = newSnap
			cur.LastBytes = sentBytes
			cur.LastMessage = fmt.Sprintf("%s replication OK: %.1f MiB -> %s (%s)", modeLabel, totalMiB, cur.TargetDataset, snapTag)
			m.saveReplicationTasksConfigLocked()
			if cb != nil {
				cb(cur.ID, cur.Name, "COMPLETED", cur.LastMessage)
			}
		}
		m.replMu.Unlock()
	}()
	return nil
}

func (m *Manager) runDueReplicationTasks(now time.Time) {
	tasks := m.ListReplicationTasks()
	for _, t := range tasks {
		if !t.Enabled || strings.ToUpper(t.State) == "RUNNING" {
			continue
		}
		if sameCronMinute(t.LastRun, now) {
			continue
		}
		if matchesCronSchedule(t.Schedule, now) {
			_ = m.RunReplicationTask(t.ID)
		}
	}
}
