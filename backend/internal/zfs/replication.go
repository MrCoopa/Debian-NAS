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
			snapName := fmt.Sprintf("%s@repl-%s-%d", taskSnap.SourceDataset, taskSnap.ID, time.Now().Unix())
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

		snapTag := fmt.Sprintf("repl-%d", time.Now().Unix())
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

		sendArgs := buildZfsSendArgs(taskSnap, baseSnap, newSnap)
		sendCmd := exec.Command("zfs", sendArgs...)

		var recvCmd *exec.Cmd
		if taskSnap.Transport == "LOCAL" {
			recvCmd = exec.Command("zfs", "receive", "-Fu", taskSnap.TargetDataset)
		} else {
			keyPath := taskSnap.SSHKeyPath
			if keyPath == "" {
				keyPath = defaultReplicationSSHKey
			}
			sshArgs := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10", "-p", fmt.Sprintf("%d", taskSnap.SSHPort)}
			if _, stErr := os.Stat(keyPath); stErr == nil {
				sshArgs = append(sshArgs, "-i", keyPath)
			}
			sshArgs = append(sshArgs, fmt.Sprintf("%s@%s", taskSnap.SSHUser, taskSnap.SSHHost), "zfs", "receive", "-Fu", taskSnap.TargetDataset)
			recvCmd = exec.Command("ssh", sshArgs...)
		}

		sendStdout, err := sendCmd.StdoutPipe()
		if err != nil {
			finishErr("Failed opening zfs send pipe: " + err.Error())
			return
		}
		var sendStderr strings.Builder
		sendCmd.Stderr = &sendStderr

		recvStdin, err := recvCmd.StdinPipe()
		if err != nil {
			finishErr("Failed opening zfs receive stdin: " + err.Error())
			return
		}
		var recvStderr strings.Builder
		recvCmd.Stderr = &recvStderr

		if err := sendCmd.Start(); err != nil {
			finishErr("Failed starting zfs send: " + err.Error())
			return
		}
		if err := recvCmd.Start(); err != nil {
			_ = sendCmd.Process.Kill()
			_ = sendCmd.Wait()
			finishErr("Failed starting zfs receive target: " + err.Error())
			return
		}

		counter := &byteCountWriter{
			onUpdate: func(b uint64) {
				m.replMu.Lock()
				if cur, ok := m.replTasks[taskSnap.ID]; ok && cur.State == "RUNNING" {
					cur.LastBytes = b
					cur.LastMessage = fmt.Sprintf("Replicating: %.1f MiB sent...", float64(b)/(1024*1024))
				}
				m.replMu.Unlock()
			},
		}
		_, copyErr := io.Copy(io.MultiWriter(recvStdin, counter), sendStdout)
		_ = recvStdin.Close()
		sendWaitErr := sendCmd.Wait()
		recvWaitErr := recvCmd.Wait()

		if copyErr != nil || sendWaitErr != nil || recvWaitErr != nil {
			errParts := []string{}
			if copyErr != nil {
				errParts = append(errParts, copyErr.Error())
			}
			if sendWaitErr != nil {
				errParts = append(errParts, "send: "+strings.TrimSpace(sendStderr.String()))
			}
			if recvWaitErr != nil {
				errParts = append(errParts, "receive: "+strings.TrimSpace(recvStderr.String()))
			}
			// Destroy unused failed snapshot cleanly
			destArgs := []string{"destroy"}
			if taskSnap.Recursive {
				destArgs = append(destArgs, "-r")
			}
			destArgs = append(destArgs, newSnap)
			_, _ = runCommand(defaultZfsTimeout, "zfs", destArgs...)
			finishErr("Replication failed: " + strings.Join(errParts, " | "))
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
		totalMiB := float64(counter.bytes) / (1024 * 1024)
		m.replMu.Lock()
		if cur, ok := m.replTasks[taskSnap.ID]; ok {
			cur.State = "COMPLETED"
			cur.LastRun = time.Now()
			cur.LastSnapshot = newSnap
			cur.LastBytes = counter.bytes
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
