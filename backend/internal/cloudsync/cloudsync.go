package cloudsync

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"debian-nas/internal/cronutil"
)

type SyncDirection string

const (
	DirectionPush SyncDirection = "PUSH" // Local -> Cloud
	DirectionPull SyncDirection = "PULL" // Cloud -> Local
)

type TransferMode string

const (
	ModeSync TransferMode = "SYNC" // Mirror source to destination (deletes missing)
	ModeCopy TransferMode = "COPY" // Copy new/modified files (keeps destination intact)
	ModeMove TransferMode = "MOVE" // Move files (deletes local after upload)
)

type JobStatus string

const (
	StatusIdle    JobStatus = "IDLE"
	StatusRunning JobStatus = "RUNNING"
	StatusSuccess JobStatus = "SUCCESS"
	StatusFailed  JobStatus = "FAILED"
)

type Remote struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // sftp, crypt, webdav, b2, s3, etc.
	Details string `json:"details,omitempty"`
}

type CreateRemoteRequest struct {
	Name               string            `json:"name"`
	Type               string            `json:"type"` // sftp, crypt, webdav, b2, s3
	Host               string            `json:"host,omitempty"`
	User               string            `json:"user,omitempty"`
	Port               int               `json:"port,omitempty"`
	Pass               string            `json:"pass,omitempty"`
	Remote             string            `json:"remote,omitempty"`
	Password           string            `json:"password,omitempty"`
	Salt               string            `json:"salt,omitempty"`
	FilenameEncryption string            `json:"filename_encryption,omitempty"` // standard, off, obfuscate
	URL                string            `json:"url,omitempty"`
	Vendor             string            `json:"vendor,omitempty"`
	Account            string            `json:"account,omitempty"`
	Key                string            `json:"key,omitempty"`
	Endpoint           string            `json:"endpoint,omitempty"`
	AccessKey          string            `json:"access_key,omitempty"`
	SecretKey          string            `json:"secret_key,omitempty"`
	Region             string            `json:"region,omitempty"`
	Extra              map[string]string `json:"extra,omitempty"`
}

func (req CreateRemoteRequest) DetailsSummary() string {
	switch strings.ToLower(req.Type) {
	case "sftp":
		port := req.Port
		if port <= 0 {
			port = 22
		}
		if req.User != "" {
			return fmt.Sprintf("%s@%s:%d", req.User, req.Host, port)
		}
		return fmt.Sprintf("%s:%d", req.Host, port)
	case "crypt":
		if strings.ToLower(req.FilenameEncryption) == "off" {
			return fmt.Sprintf("Encrypted (Plain Filenames) -> %s", req.Remote)
		}
		return fmt.Sprintf("Encrypted -> %s", req.Remote)
	case "webdav":
		return req.URL
	case "b2":
		if req.Account != "" {
			return fmt.Sprintf("Account: %s", req.Account)
		}
		return "Backblaze B2"
	case "s3":
		if req.Endpoint != "" {
			return req.Endpoint
		}
		return "Amazon S3"
	default:
		return strings.ToUpper(req.Type)
	}
}

type TransferEntry struct {
	Path   string `json:"path"`
	Action string `json:"action"` // e.g. "Copied (new)", "Copied (replaced existing)", "Deleted", "Moved"
	Time   string `json:"time,omitempty"`
}

const maxStoredTransfers = 500

type SyncJob struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Description        string          `json:"description,omitempty"`
	SourcePath         string          `json:"source_path"`                 // e.g. "/mnt/DATA"
	RemoteTarget       string          `json:"remote_target"`               // e.g. "hetzner_storagebox:backup/DATA"
	RemoteCredential   string          `json:"remote_credential,omitempty"` // e.g. "hetzner_storagebox"
	RemotePath         string          `json:"remote_path,omitempty"`       // e.g. "backup/DATA"
	Direction          SyncDirection   `json:"direction"`
	TransferMode       TransferMode    `json:"transfer_mode,omitempty"` // SYNC, COPY, MOVE
	UseSnapshot        bool            `json:"use_snapshot,omitempty"`  // Take temporary recursive ZFS snapshot before PUSH
	DryRun             bool            `json:"dry_run,omitempty"`
	EncryptionEnabled  bool            `json:"encryption_enabled,omitempty"`
	EncryptionPassword string          `json:"encryption_password,omitempty"`
	EncryptionSalt     string          `json:"encryption_salt,omitempty"`
	FilenameEncryption string          `json:"filename_encryption,omitempty"` // "standard", "off", "obfuscate"
	Schedule           string          `json:"schedule"`                      // e.g. "0 3 45 * *"
	FrequencyText      string          `json:"frequency_text,omitempty"`
	NextRunText        string          `json:"next_run_text,omitempty"`
	LastRunText        string          `json:"last_run_text,omitempty"`
	BandwidthLimit     string          `json:"bandwidth_limit"` // e.g. "50M"
	Exclude            []string        `json:"exclude,omitempty"` // rclone --exclude patterns (e.g. "replica/**", "*.tmp")
	Status             JobStatus       `json:"status"`
	LastRun            time.Time       `json:"last_run"`
	LastMessage        string          `json:"last_message"`
	LastTransfers      []TransferEntry `json:"last_transfers,omitempty"`
	LastTransferCount  int             `json:"last_transfer_count,omitempty"`
	Enabled            bool            `json:"enabled"`
}

func (j *SyncJob) GetExcludeText() string {
	return strings.Join(j.Exclude, "\n")
}

// ParseExcludePatterns parses newline- or comma-separated rclone exclude patterns safely.
func ParseExcludePatterns(raw string) []string {
	var parts []string
	for _, line := range strings.Split(raw, "\n") {
		for _, tok := range strings.Split(line, ",") {
			if p := strings.TrimSpace(tok); p != "" {
				parts = append(parts, p)
			}
		}
	}
	return SanitizeExcludePatterns(parts)
}

// SanitizeExcludePatterns validates and deduplicates rclone --exclude patterns.
// Patterns starting with '-' are rejected so user input can never inject rclone flags.
func SanitizeExcludePatterns(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" || strings.HasPrefix(p, "-") || strings.ContainsAny(p, "\r\n\x00") {
			continue
		}
		if len(p) > 256 {
			p = p[:256]
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (j *SyncJob) GetTarget() string {
	if j.EncryptionEnabled {
		return fmt.Sprintf("cs_crypt_%s:", j.ID)
	}
	if j.RemoteTarget != "" {
		return j.RemoteTarget
	}
	if j.RemoteCredential != "" {
		sub := strings.TrimPrefix(j.RemotePath, "/")
		return fmt.Sprintf("%s:%s", j.RemoteCredential, sub)
	}
	return ""
}

func (j *SyncJob) GetRemoteCredential() string {
	if j.RemoteCredential != "" {
		return j.RemoteCredential
	}
	if idx := strings.Index(j.RemoteTarget, ":"); idx != -1 {
		return j.RemoteTarget[:idx]
	}
	return ""
}

func (j *SyncJob) GetRemotePath() string {
	if j.RemotePath != "" {
		return j.RemotePath
	}
	if idx := strings.Index(j.RemoteTarget, ":"); idx != -1 {
		return j.RemoteTarget[idx+1:]
	}
	return ""
}

func (j *SyncJob) GetDisplayTarget() string {
	base := ""
	if j.RemoteCredential != "" {
		sub := strings.TrimPrefix(j.RemotePath, "/")
		base = fmt.Sprintf("%s:%s", j.RemoteCredential, sub)
	} else if j.RemoteTarget != "" {
		base = j.RemoteTarget
	}
	if j.EncryptionEnabled {
		if strings.ToLower(j.FilenameEncryption) == "off" {
			return fmt.Sprintf("%s [🔒 Encrypted (Plain Names)]", base)
		}
		return fmt.Sprintf("%s [🔒 Encrypted (AES-256)]", base)
	}
	return base
}

func (j *SyncJob) GetTransferMode() string {
	if j.TransferMode != "" {
		return string(j.TransferMode)
	}
	return string(ModeSync)
}

func (j *SyncJob) GetDescription() string {
	if j.Description != "" {
		return j.Description
	}
	if j.Name != "" {
		return j.Name
	}
	return "Cloud Sync Job"
}

func (j *SyncJob) GetFrequency() string {
	if strings.TrimSpace(j.FrequencyText) != "" {
		return j.FrequencyText
	}
	return cronutil.FormatFrequency(j.Schedule, "At 02:00 (02:00 AM), every day,...")
}

func (j *SyncJob) GetNextRun() string {
	if !j.Enabled {
		return "Disabled"
	}
	now := time.Now()
	next := cronutil.NextRun(j.Schedule, now)
	if !next.IsZero() {
		return cronutil.FormatRelativeFuture(next.Sub(now))
	}
	if strings.TrimSpace(j.NextRunText) != "" {
		return j.NextRunText
	}
	return "Scheduled"
}

func (j *SyncJob) GetLastRun() string {
	if j.LastRun.IsZero() {
		if strings.TrimSpace(j.LastRunText) != "" {
			return j.LastRunText
		}
		return "Never"
	}
	return cronutil.FormatRelativePast(time.Since(j.LastRun))
}

func (j *SyncJob) GetStateClass() string {
	switch j.Status {
	case StatusRunning:
		return "running"
	case StatusFailed:
		return "failed"
	case StatusSuccess:
		return "completed"
	default:
		return "idle"
	}
}

func (j *SyncJob) GetStateLabel() string {
	switch j.Status {
	case StatusRunning:
		if strings.Contains(strings.ToLower(j.LastMessage), "restore") {
			return "Restoring"
		}
		return "Running"
	case StatusFailed:
		return "Failed"
	case StatusSuccess:
		return "Completed"
	default:
		return "Idle"
	}
}

type runningTask struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
}

var (
	rcloneNoOutputTimeout = 10 * time.Minute
	rcloneStallTimeout    = 20 * time.Minute
	rcloneFileMu          sync.Mutex
	rcloneExtraKeyRegex   = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)
)

type Manager struct {
	mu           sync.RWMutex
	eventMu      sync.RWMutex
	mockMode     bool
	rcloneConfig string
	configPath   string
	remotes      []Remote
	jobs         map[string]*SyncJob
	running      map[string]*runningTask
	onJobEvent   func(jobID, name, status, message string)
}

func (m *Manager) SetOnJobEvent(fn func(jobID, name, status, message string)) {
	m.eventMu.Lock()
	defer m.eventMu.Unlock()
	m.onJobEvent = fn
}

func (m *Manager) notifyJobEvent(jobID, name, status, message string) {
	m.eventMu.RLock()
	fn := m.onJobEvent
	m.eventMu.RUnlock()
	if fn != nil {
		go fn(jobID, name, status, message)
	}
}

func NewManager(mockMode bool, rcloneConfig string) *Manager {
	m := &Manager{
		mockMode:     mockMode || runtime.GOOS != "linux",
		rcloneConfig: rcloneConfig,
		configPath:   "/etc/nas/cloudsync.json",
		jobs:         make(map[string]*SyncJob),
		running:      make(map[string]*runningTask),
	}

	if m.mockMode {
		m.initMockCloudSync()
	} else {
		ensureSftpKnownHostsInConfigFile(m.rcloneConfig)
		CleanupOrphanedSnapshotMounts()
		m.loadJobsConfig()
	}

	// Start background scheduler
	go m.startScheduler()

	return m
}

func (m *Manager) initMockCloudSync() {
	m.remotes = []Remote{
		{Name: "hetzner_storagebox", Type: "sftp", Details: "u123456@u123456.your-storagebox.de:23"},
		{Name: "hetzner-crypt", Type: "crypt", Details: "Encrypted -> hetzner_storagebox:backup"},
		{Name: "b2_backup", Type: "b2", Details: "Backblaze B2"},
	}

	m.jobs["job-1"] = &SyncJob{
		ID:               "job-1",
		Name:             "DATA Hetzner Upload",
		Description:      "DATA Hetzner Upload",
		SourcePath:       "/mnt/DATA",
		RemoteTarget:     "hetzner_storagebox:backup/DATA",
		RemoteCredential: "hetzner_storagebox",
		RemotePath:       "backup/DATA",
		Direction:        DirectionPush,
		TransferMode:     ModeSync,
		Schedule:         "45 3 * * 2", // At 03:45 only on Tuesday
		FrequencyText:    "At 03:45 (03:45 AM), only on Tuesday,...",
		BandwidthLimit:   "50M",
		Status:           StatusSuccess,
		LastRun:          time.Now().Add(-26 * time.Hour),
		LastMessage:      "Completed: 324.4 GB synced",
		Enabled:          true,
	}

	m.jobs["job-2"] = &SyncJob{
		ID:               "job-2",
		Name:             "HetznerUpload mailarchiver",
		Description:      "HetznerUpload mailarchiver",
		SourcePath:       "/mnt/SSD-MIRROR/mail-archiver",
		RemoteTarget:     "hetzner-crypt:mail-archiver",
		RemoteCredential: "hetzner-crypt",
		RemotePath:       "mail-archiver",
		Direction:        DirectionPush,
		TransferMode:     ModeCopy,
		Schedule:         "0 2 * * *", // At 02:00 every day
		FrequencyText:    "At 02:00 (02:00 AM), every day",
		BandwidthLimit:   "50M",
		Status:           StatusSuccess,
		LastRun:          time.Now().Add(-13 * time.Hour),
		LastMessage:      "Completed: 45.2 GB copied",
		Enabled:          true,
	}
}

func (m *Manager) ToggleJob(jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	job, exists := m.jobs[jobID]
	if !exists {
		return fmt.Errorf("job not found: %s", jobID)
	}

	job.Enabled = !job.Enabled
	m.saveJobsConfig()
	return nil
}

func formatRemoteType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "sftp":
		return "Hetzner Storage Box / SFTP"
	case "crypt":
		return "Encrypted Volume (Crypt)"
	case "webdav":
		return "WebDAV / Nextcloud"
	case "b2":
		return "Backblaze B2"
	case "s3":
		return "Amazon S3 / S3-Compatible"
	default:
		return strings.ToUpper(t)
	}
}

func (m *Manager) ListRemotes() ([]Remote, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.mockMode {
		var list []Remote
		for _, r := range m.remotes {
			if strings.HasPrefix(r.Name, "cs_crypt_") {
				continue
			}
			list = append(list, r)
		}
		return list, nil
	}

	args := []string{"listremotes", "--long"}
	if m.rcloneConfig != "" {
		args = append(args, "--config", m.rcloneConfig)
	}

	cmd := exec.Command("rclone", args...)
	out, err := cmd.Output()
	if err != nil {
		var list []Remote
		for _, r := range m.remotes {
			if strings.HasPrefix(r.Name, "cs_crypt_") {
				continue
			}
			list = append(list, r)
		}
		return list, nil // fallback to cached
	}

	var remotes []Remote
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			name := strings.TrimSuffix(parts[0], ":")
			if strings.HasPrefix(name, "cs_crypt_") {
				continue
			}
			remType := parts[1]
			remotes = append(remotes, Remote{
				Name:    name,
				Type:    remType,
				Details: formatRemoteType(remType),
			})
		}
	}
	return remotes, nil
}

func (m *Manager) CreateRemote(req CreateRemoteRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createRemoteLocked(req)
}

func buildCreateRemoteArgs(req CreateRemoteRequest, rcloneConfig string) ([]string, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		return nil, fmt.Errorf("remote name cannot be empty")
	}
	if strings.HasPrefix(req.Name, "-") {
		return nil, fmt.Errorf("remote name cannot start with '-'")
	}
	if strings.ContainsAny(req.Name, ":/ \\*?\"<>|\n\r\x00") {
		return nil, fmt.Errorf("remote name cannot contain spaces or special characters (: / \\ * ? < > |)")
	}
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))
	if req.Type == "" {
		return nil, fmt.Errorf("remote type is required")
	}
	if strings.HasPrefix(req.Type, "-") || strings.ContainsAny(req.Type, " \t\n\r\x00") {
		return nil, fmt.Errorf("invalid remote type '%s'", req.Type)
	}

	args := []string{"config", "create", req.Name, req.Type}
	if rcloneConfig != "" {
		args = append(args, "--config", rcloneConfig)
	}

	switch req.Type {
	case "sftp":
		if req.Host == "" {
			return nil, fmt.Errorf("SFTP host is required (e.g. uXXXXX.your-storagebox.de)")
		}
		port := req.Port
		if port <= 0 {
			port = 22
		}
		args = append(args, fmt.Sprintf("host=%s", req.Host))
		if req.User != "" {
			args = append(args, fmt.Sprintf("user=%s", req.User))
		}
		args = append(args, fmt.Sprintf("port=%d", port))
		if req.Pass != "" {
			args = append(args, fmt.Sprintf("pass=%s", req.Pass))
		}
		args = append(args, "known_hosts_file=none")
	case "crypt":
		if req.Remote == "" {
			return nil, fmt.Errorf("underlying remote is required for crypt (e.g. hetzner_storagebox:backup)")
		}
		args = append(args, fmt.Sprintf("remote=%s", req.Remote))
		if req.Password != "" {
			args = append(args, fmt.Sprintf("password=%s", req.Password))
		}
		if req.Salt != "" {
			// In rclone crypt remotes, the salt parameter is 'password2' (NOT 'salt').
			args = append(args, fmt.Sprintf("password2=%s", req.Salt))
		}
		fnEnc := strings.ToLower(strings.TrimSpace(req.FilenameEncryption))
		if fnEnc == "off" {
			args = append(args, "filename_encryption=off", "directory_name_encryption=false")
		} else if fnEnc == "obfuscate" {
			args = append(args, "filename_encryption=obfuscate")
		} else {
			args = append(args, "filename_encryption=standard", "directory_name_encryption=true")
		}
	case "webdav":
		if req.URL == "" {
			return nil, fmt.Errorf("WebDAV URL is required")
		}
		args = append(args, fmt.Sprintf("url=%s", req.URL))
		if req.User != "" {
			args = append(args, fmt.Sprintf("user=%s", req.User))
		}
		if req.Pass != "" {
			args = append(args, fmt.Sprintf("pass=%s", req.Pass))
		}
		if req.Vendor != "" {
			args = append(args, fmt.Sprintf("vendor=%s", req.Vendor))
		}
	case "b2":
		if req.Account != "" {
			args = append(args, fmt.Sprintf("account=%s", req.Account))
		}
		if req.Key != "" {
			args = append(args, fmt.Sprintf("key=%s", req.Key))
		}
	case "s3":
		args = append(args, "provider=Other", "env_auth=false")
		if req.AccessKey != "" {
			args = append(args, fmt.Sprintf("access_key_id=%s", req.AccessKey))
		}
		if req.SecretKey != "" {
			args = append(args, fmt.Sprintf("secret_access_key=%s", req.SecretKey))
		}
		if req.Endpoint != "" {
			args = append(args, fmt.Sprintf("endpoint=%s", req.Endpoint))
		}
		if req.Region != "" {
			args = append(args, fmt.Sprintf("region=%s", req.Region))
		}
	}

	var extraKeys []string
	for k := range req.Extra {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		v := req.Extra[k]
		if k == "" || v == "" {
			continue
		}
		if !rcloneExtraKeyRegex.MatchString(k) {
			return nil, fmt.Errorf("invalid rclone option key '%s'", k)
		}
		if strings.ContainsAny(v, "\n\r\x00") {
			return nil, fmt.Errorf("rclone option value for '%s' contains invalid control characters", k)
		}
		args = append(args, fmt.Sprintf("%s=%s", k, v))
	}
	return args, nil
}

func (m *Manager) createRemoteLocked(req CreateRemoteRequest) error {
	args, err := buildCreateRemoteArgs(req, m.rcloneConfig)
	if err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))

	if m.mockMode {
		summary := req.DetailsSummary()
		for i, r := range m.remotes {
			if r.Name == req.Name {
				m.remotes[i] = Remote{Name: req.Name, Type: req.Type, Details: summary}
				return nil
			}
		}
		m.remotes = append(m.remotes, Remote{Name: req.Name, Type: req.Type, Details: summary})
		return nil
	}

	rcloneFileMu.Lock()
	defer rcloneFileMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "rclone", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("rclone config create failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	return nil
}

func (m *Manager) DeleteRemote(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleteRemoteLocked(name)
}

func (m *Manager) deleteRemoteLocked(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("remote name is required")
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid remote name '%s'", name)
	}

	if m.mockMode {
		var filtered []Remote
		for _, r := range m.remotes {
			if r.Name != name {
				filtered = append(filtered, r)
			}
		}
		m.remotes = filtered
		return nil
	}

	rcloneFileMu.Lock()
	defer rcloneFileMu.Unlock()
	args := []string{"config", "delete", name}
	if m.rcloneConfig != "" {
		args = append(args, "--config", m.rcloneConfig)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "rclone", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("rclone config delete failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) TestRemote(name string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()

	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("remote name is required")
	}

	if m.mockMode {
		if strings.HasPrefix(name, "invalid") || name == "error_remote" {
			return fmt.Errorf("connection refused")
		}
		return nil
	}

	ensureSftpKnownHostsInConfigFile(m.rcloneConfig)
	args := []string{"lsd", name + ":", "--max-depth", "1", "--contimeout", "5s"}
	if m.rcloneConfig != "" {
		args = append(args, "--config", m.rcloneConfig)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "rclone", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		if outStr != "" {
			return fmt.Errorf("%s", outStr)
		}
		return fmt.Errorf("connection test failed: %w", err)
	}
	return nil
}

func (m *Manager) TriggerJob(jobID string) error {
	return m.triggerJobExecution(jobID, false, false)
}

func (m *Manager) TriggerJobWithOptions(jobID string, dryRun bool) error {
	return m.triggerJobExecution(jobID, dryRun, false)
}

// RestoreJob performs a one-time safe PULL (rclone copy from Cloud -> Local SourcePath, with automatic decryption if encrypted)
// without permanently modifying the job's scheduled PUSH direction.
func (m *Manager) RestoreJob(jobID string) error {
	return m.triggerJobExecution(jobID, false, true)
}

func (m *Manager) AbortJob(jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	job, exists := m.jobs[jobID]
	if !exists {
		return fmt.Errorf("job not found")
	}

	if rt, ok := m.running[jobID]; ok {
		if rt.cancel != nil {
			rt.cancel()
		}
		if rt.cmd != nil && rt.cmd.Process != nil {
			_ = rt.cmd.Process.Kill()
		}
		delete(m.running, jobID)
	}

	job.Status = StatusFailed
	job.LastMessage = "Aborted by user"
	job.LastRun = time.Now()
	m.saveJobsConfig()
	jobName := job.Name

	if runtime.GOOS == "linux" {
		_ = exec.Command("logger", "-t", "debian-nas-cloudsync", fmt.Sprintf("Job %s aborted by user", job.ID)).Run()
		cryptTarget := fmt.Sprintf("cs_crypt_%s:", job.ID)
		_ = exec.Command("pkill", "-f", cryptTarget).Run()
	}
	m.notifyJobEvent(jobID, jobName, string(StatusFailed), "Aborted by user")
	return nil
}

func (m *Manager) triggerJobExecution(jobID string, dryRun bool, forceRestorePull bool) error {
	m.mu.Lock()
	job, exists := m.jobs[jobID]
	if !exists {
		m.mu.Unlock()
		return fmt.Errorf("job not found")
	}

	if job.Status == StatusRunning {
		if _, active := m.running[jobID]; active || m.mockMode {
			m.mu.Unlock()
			return fmt.Errorf("job is already running")
		}
		job.Status = StatusIdle
	}

	target := job.GetTarget()
	if target == "" {
		target = job.RemoteTarget
	}
	if target == "" || !strings.Contains(target, ":") {
		m.mu.Unlock()
		return fmt.Errorf("No valid cloud destination configured (missing remote prefix with colon, e.g. hetzner:backup). Please select a Cloud Credential.")
	}

	if job.EncryptionEnabled {
		if job.EncryptionPassword == "" {
			m.mu.Unlock()
			return fmt.Errorf("encryption is enabled for job '%s' but no encryption password is set", job.Name)
		}
		cryptName := fmt.Sprintf("cs_crypt_%s", job.ID)
		underlying := ""
		if job.RemoteCredential != "" {
			underlying = fmt.Sprintf("%s:%s", job.RemoteCredential, strings.TrimPrefix(job.RemotePath, "/"))
		} else if job.RemoteTarget != "" {
			underlying = job.RemoteTarget
		}
		if underlying != "" {
			fnEnc := job.FilenameEncryption
			if fnEnc == "" {
				fnEnc = "standard"
			}
			if err := m.createRemoteLocked(CreateRemoteRequest{
				Name:               cryptName,
				Type:               "crypt",
				Remote:             underlying,
				Password:           job.EncryptionPassword,
				Salt:               job.EncryptionSalt,
				FilenameEncryption: fnEnc,
			}); err != nil {
				m.mu.Unlock()
				return fmt.Errorf("failed to configure encrypted remote: %w", err)
			}
		}
	}

	effectiveDryRun := !forceRestorePull && (dryRun || job.DryRun)
	ctx, cancel := context.WithCancel(context.Background())
	rt := &runningTask{cancel: cancel}
	m.running[jobID] = rt

	job.Status = StatusRunning
	job.LastTransfers = nil
	job.LastTransferCount = 0
	if forceRestorePull {
		job.LastMessage = "Restore from cloud in progress..."
	} else if effectiveDryRun {
		job.LastMessage = "Dry run in progress..."
	} else {
		job.LastMessage = "Sync in progress..."
	}
	jobSnap := *job
	m.mu.Unlock()
	m.notifyJobEvent(jobID, jobSnap.Name, string(StatusRunning), jobSnap.LastMessage)

	go func() {
		defer func() {
			m.mu.Lock()
			if m.running[jobID] == rt {
				delete(m.running, jobID)
			}
			m.mu.Unlock()
		}()

		if m.mockMode {
			select {
			case <-time.After(1 * time.Second):
			case <-ctx.Done():
				m.mu.Lock()
				if curJob, ok := m.jobs[jobID]; ok && m.running[jobID] == rt {
					curJob.Status = StatusFailed
					curJob.LastRun = time.Now()
					curJob.LastMessage = "Aborted by user"
					m.saveJobsConfig()
					m.mu.Unlock()
					m.notifyJobEvent(jobID, jobSnap.Name, string(StatusFailed), "Aborted by user")
					return
				}
				m.mu.Unlock()
				return
			}
			m.mu.Lock()
			curJob, ok := m.jobs[jobID]
			if !ok || m.running[jobID] != rt {
				m.mu.Unlock()
				return
			}
			curJob.Status = StatusSuccess
			curJob.LastRun = time.Now()
			if forceRestorePull {
				curJob.LastMessage = "Restore completed: files restored from cloud"
				curJob.LastTransfers = []TransferEntry{
					{Path: "Documents/Tax_2025.pdf", Action: "Copied (new)", Time: time.Now().Format("15:04:05")},
					{Path: "Photos/2026-12/IMG_1024.jpg", Action: "Copied (replaced existing)", Time: time.Now().Format("15:04:05")},
				}
				curJob.LastTransferCount = len(curJob.LastTransfers)
			} else if effectiveDryRun {
				curJob.LastMessage = "Dry run completed: 0 bytes modified (Trial)"
				curJob.LastTransfers = []TransferEntry{
					{Path: "Backups/db_dump.sql.zst", Action: "Skipped copy (dry-run)", Time: time.Now().Format("15:04:05")},
				}
				curJob.LastTransferCount = len(curJob.LastTransfers)
			} else {
				curJob.LastMessage = "Completed: 324 MB transferred"
				curJob.LastTransfers = []TransferEntry{
					{Path: "Backups/vm-101-disk-0.qcow2", Action: "Copied (replaced existing)", Time: time.Now().Format("15:04:05")},
					{Path: "Documents/Invoices/2026-12.pdf", Action: "Copied (new)", Time: time.Now().Format("15:04:05")},
					{Path: "Temp/old_cache.tmp", Action: "Deleted", Time: time.Now().Format("15:04:05")},
				}
				curJob.LastTransferCount = len(curJob.LastTransfers)
			}
			lastMsg := curJob.LastMessage
			m.saveJobsConfig()
			m.mu.Unlock()
			m.notifyJobEvent(jobID, jobSnap.Name, string(StatusSuccess), lastMsg)
			return
		}

		action := "sync"
		switch jobSnap.TransferMode {
		case ModeCopy:
			action = "copy"
		case ModeMove:
			action = "move"
		default:
			action = "sync"
		}
		if forceRestorePull {
			// Always use non-destructive 'copy' during a 1-click Restore so local files are never deleted
			action = "copy"
		}

		srcPath := jobSnap.SourcePath
		if _, err := os.Stat(srcPath); os.IsNotExist(err) {
			candidate := "/mnt/" + strings.TrimPrefix(srcPath, "/")
			if info, err2 := os.Stat(candidate); err2 == nil && info.IsDir() {
				srcPath = candidate
				m.mu.Lock()
				if curJob, ok := m.jobs[jobID]; ok && m.running[jobID] == rt {
					curJob.SourcePath = candidate
					m.saveJobsConfig()
				}
				m.mu.Unlock()
			} else if !strings.HasPrefix(srcPath, "/mnt/") && runtime.GOOS == "linux" {
				srcPath = candidate
			}
		}

		rcloneSrcPath := srcPath
		if jobSnap.UseSnapshot && !forceRestorePull && jobSnap.Direction != DirectionPull {
			m.mu.Lock()
			if curJob, ok := m.jobs[jobID]; ok && m.running[jobID] == rt {
				curJob.LastMessage = "Creating ZFS snapshot..."
			}
			m.mu.Unlock()

			snapMountPath, snapFullName, cleanupFn, snapErr := prepareZfsSnapshotSource(srcPath, jobID, jobSnap.Exclude)
			if snapErr != nil {
				m.mu.Lock()
				if curJob, ok := m.jobs[jobID]; ok && m.running[jobID] == rt {
					curJob.LastRun = time.Now()
					curJob.Status = StatusFailed
					curJob.LastMessage = "Snapshot error: " + snapErr.Error()
					m.saveJobsConfig()
				}
				m.mu.Unlock()
				m.notifyJobEvent(jobID, jobSnap.Name, string(StatusFailed), "Snapshot error: "+snapErr.Error())
				return
			}
			defer cleanupFn()
			rcloneSrcPath = snapMountPath
			if runtime.GOOS == "linux" && snapFullName != "" {
				_ = exec.Command("logger", "-t", "debian-nas-cloudsync", fmt.Sprintf("Job %s mounted ZFS snapshot %s at %s", jobSnap.ID, snapFullName, snapMountPath)).Run()
			}
		}

		var args []string
		args = append(args, action)
		if forceRestorePull || jobSnap.Direction == DirectionPull {
			args = append(args, target, srcPath)
		} else {
			args = append(args, rcloneSrcPath, target)
		}

		ensureSftpKnownHostsInConfigFile(m.rcloneConfig)
		if m.rcloneConfig != "" {
			args = append(args, "--config", m.rcloneConfig)
		}
		args = append(args,
			"--create-empty-src-dirs",
			"--exclude", ".zfs/**",
		)
		for _, ex := range SanitizeExcludePatterns(jobSnap.Exclude) {
			args = append(args, "--exclude", ex)
		}
		args = append(args,
			"--skip-links",
			"--contimeout", "30s",
			"--timeout", "5m",
			"--retries", "3",
			"--low-level-retries", "10",
		)
		if effectiveDryRun {
			args = append(args, "--dry-run")
		}
		if jobSnap.BandwidthLimit != "" && jobSnap.BandwidthLimit != "0" {
			args = append(args, "--bwlimit", jobSnap.BandwidthLimit)
		}
		args = append(args, "-v", "--stats", "2s", "--stats-one-line", "--stats-log-level", "NOTICE")

		cmd := exec.CommandContext(ctx, "rclone", args...)
		outStr, stalledReason, err := m.executeRcloneCmdWithTask(ctx, cancel, jobID, job, rt, cmd, forceRestorePull)

		m.mu.Lock()
		curJob, ok := m.jobs[jobID]
		if !ok || m.running[jobID] != rt {
			// Job was deleted or superseded by AbortJob + fresh restart; do not clobber new run state.
			m.mu.Unlock()
			return
		}
		curJob.LastRun = time.Now()
		if stalledReason != "" {
			curJob.Status = StatusFailed
			curJob.LastMessage = "Error: " + stalledReason
		} else if ctx.Err() == context.Canceled {
			curJob.Status = StatusFailed
			curJob.LastMessage = "Aborted by user"
		} else if err != nil {
			curJob.Status = StatusFailed
			curJob.LastMessage = summarizeRcloneErrorOutput(err, outStr)
		} else {
			curJob.Status = StatusSuccess
			msg := summarizeRcloneSuccessOutput(outStr, effectiveDryRun)
			if forceRestorePull {
				msg = strings.Replace(msg, "Completed", "Restore completed", 1)
			}
			curJob.LastMessage = msg
		}
		lastMsg := curJob.LastMessage
		lastStatus := curJob.Status
		m.saveJobsConfig()
		m.mu.Unlock()

		if runtime.GOOS == "linux" {
			_ = exec.Command("logger", "-t", "debian-nas-cloudsync", fmt.Sprintf("Job %s (%s): %s", jobSnap.ID, action, lastMsg)).Run()
			if (forceRestorePull || jobSnap.Direction == DirectionPull) && lastStatus == StatusSuccess {
				_ = FixPermissionsPath(srcPath)
			}
		}
		m.notifyJobEvent(jobID, jobSnap.Name, string(lastStatus), lastMsg)
	}()

	return nil
}

// executeRcloneCmd runs cmd using a single combined stdout+stderr pipe (avoiding the
// io.MultiReader(stdout, stderr) 64 KB pipe buffer deadlock), streams live rclone stats
// updates into job.LastMessage, and terminates stalled transfers via an inactivity watchdog.
func (m *Manager) executeRcloneCmd(ctx context.Context, cancel context.CancelFunc, jobID string, job *SyncJob, cmd *exec.Cmd, forceRestorePull bool) (string, string, error) {
	return m.executeRcloneCmdWithTask(ctx, cancel, jobID, job, nil, cmd, forceRestorePull)
}

func (m *Manager) executeRcloneCmdWithTask(ctx context.Context, cancel context.CancelFunc, jobID string, job *SyncJob, rt *runningTask, cmd *exec.Cmd, forceRestorePull bool) (string, string, error) {
	stdout, errOut := cmd.StdoutPipe()
	if errOut != nil {
		out, err := cmd.CombinedOutput()
		return string(out), "", err
	}
	// Share the exact same OS pipe file descriptor for both stdout and stderr so stderr
	// is drained in real time without waiting for stdout EOF.
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		return "", "", fmt.Errorf("failed to start rclone: %w", err)
	}
	if rt != nil {
		// Publish started cmd only after cmd.Start() sets cmd.Process to avoid racing with AbortJob.
		m.mu.Lock()
		if m.running[jobID] == rt {
			rt.cmd = cmd
		}
		m.mu.Unlock()
	}

	var outputBuf bytes.Buffer
	var outMu sync.Mutex
	now := time.Now()
	lastOutputAt := now
	lastProgressAt := now
	lastStatsLine := ""

	var stallMu sync.Mutex
	stalledReason := ""
	watchdogDone := make(chan struct{})

	go func() {
		interval := 5 * time.Second
		if rcloneNoOutputTimeout < interval {
			interval = rcloneNoOutputTimeout / 2
		}
		if rcloneStallTimeout < interval {
			interval = rcloneStallTimeout / 2
		}
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-watchdogDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				tNow := time.Now()
				outMu.Lock()
				sinceOut := tNow.Sub(lastOutputAt)
				sinceProg := tNow.Sub(lastProgressAt)
				outMu.Unlock()

				if sinceOut > rcloneNoOutputTimeout {
					stallMu.Lock()
					stalledReason = fmt.Sprintf("transfer stalled (no output from rclone for %s)", rcloneNoOutputTimeout.Round(time.Second))
					stallMu.Unlock()
					if cancel != nil {
						cancel()
					}
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					return
				}
				if sinceProg > rcloneStallTimeout {
					stallMu.Lock()
					stalledReason = fmt.Sprintf("transfer stalled (0 B/s for %s, SFTP connection timed out)", rcloneStallTimeout.Round(time.Second))
					stallMu.Unlock()
					if cancel != nil {
						cancel()
					}
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					return
				}
			}
		}
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	scanner.Split(scanLinesOrCR)

	for scanner.Scan() {
		line := scanner.Text()
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}

		tNow := time.Now()
		outMu.Lock()
		lastOutputAt = tNow
		if outputBuf.Len() > 64*1024 {
			b := outputBuf.Bytes()
			keep := append([]byte(nil), b[len(b)-32*1024:]...)
			outputBuf.Reset()
			outputBuf.Write(keep)
		}
		outputBuf.WriteString(trim + "\n")
		outMu.Unlock()

		lower := strings.ToLower(trim)
		if strings.Contains(lower, "no host key validation is being performed") ||
			strings.Contains(lower, "known_hosts_file") {
			continue
		}

		if entry, ok := parseRcloneTransferLine(trim); ok {
			if entry.Time == "" {
				entry.Time = tNow.Format("15:04:05")
			}
			outMu.Lock()
			lastProgressAt = tNow
			outMu.Unlock()
			m.mu.Lock()
			if job != nil {
				job.LastTransferCount++
				if len(job.LastTransfers) < maxStoredTransfers {
					job.LastTransfers = append(job.LastTransfers, entry)
				}
			}
			m.mu.Unlock()
			continue
		}

		cleanLine := stripRcloneNoticePrefix(trim)
		if strings.Contains(cleanLine, "Transferred:") || strings.Contains(cleanLine, "ETA") || strings.Contains(cleanLine, "%") {
			cleanStats := strings.TrimSpace(strings.TrimPrefix(cleanLine, "Transferred:"))
			outMu.Lock()
			if cleanStats != lastStatsLine || !strings.Contains(cleanStats, "0 B/s") {
				lastProgressAt = tNow
				lastStatsLine = cleanStats
			}
			outMu.Unlock()

			m.mu.Lock()
			if job != nil && job.Status == StatusRunning {
				prefix := "Syncing: "
				if forceRestorePull {
					prefix = "Restoring: "
				}
				job.LastMessage = prefix + cleanStats
			}
			m.mu.Unlock()
		} else {
			outMu.Lock()
			lastProgressAt = tNow
			outMu.Unlock()
		}
	}

	close(watchdogDone)
	_, _ = io.Copy(io.Discard, stdout)
	err := cmd.Wait()

	outMu.Lock()
	outStr := outputBuf.String()
	outMu.Unlock()

	stallMu.Lock()
	sReason := stalledReason
	stallMu.Unlock()

	return outStr, sReason, err
}

func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' {
			line := data[:i]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			return i + 1, line, nil
		}
		if b == '\r' {
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if !atEOF {
				return 0, nil, nil
			}
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func stripRcloneNoticePrefix(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "* ")
	if idx := strings.Index(s, "NOTICE:"); idx != -1 {
		prefix := strings.TrimSpace(s[:idx])
		if len(prefix) >= 10 && (strings.Contains(prefix, "/") || strings.Contains(prefix, "-")) {
			s = strings.TrimSpace(s[idx+len("NOTICE:"):])
		}
	}
	return s
}

var (
	rcloneLogPrefixRegex = regexp.MustCompile(`^(?:\d{4}[/-]\d{2}[/-]\d{2}\s+(\d{2}:\d{2}:\d{2})\s+)?(?:INFO|NOTICE|WARNING|ERROR)\s*:\s*`)
)

func parseRcloneTransferLine(line string) (TransferEntry, bool) {
	s := strings.TrimSpace(line)
	if s == "" {
		return TransferEntry{}, false
	}

	var timeStr string
	// Standard rclone log format: "2026/12/07 09:24:23 INFO  : path/to/file: Copied (new)"
	if m := rcloneLogPrefixRegex.FindStringSubmatchIndex(s); len(m) >= 4 {
		if m[2] >= 0 && m[3] > m[2] {
			timeStr = s[m[2]:m[3]]
		}
		s = strings.TrimSpace(s[m[1]:])
	}

	// Dry-run lines often look like "NOTICE: path/to/file: Skipped copy as --dry-run is set (size 1.2Gi)"
	// Normal -v lines look like "path/to/file: Copied (new)" or "path/to/file: Deleted"
	colonIdx := strings.LastIndex(s, ": ")
	if colonIdx <= 0 {
		return TransferEntry{}, false
	}
	filePath := strings.TrimSpace(s[:colonIdx])
	action := strings.TrimSpace(s[colonIdx+2:])
	if filePath == "" || action == "" {
		return TransferEntry{}, false
	}

	lowAct := strings.ToLower(action)
	isTransfer := strings.HasPrefix(lowAct, "copied (") ||
		lowAct == "copied" ||
		strings.HasPrefix(lowAct, "moved (") ||
		lowAct == "moved" ||
		lowAct == "deleted" ||
		strings.HasPrefix(lowAct, "updated ") ||
		strings.HasPrefix(lowAct, "skipped copy") ||
		strings.HasPrefix(lowAct, "skipped delete") ||
		strings.HasPrefix(lowAct, "skipped move") ||
		strings.HasPrefix(lowAct, "skipped set")
	if !isTransfer {
		return TransferEntry{}, false
	}

	return TransferEntry{
		Path:   filePath,
		Action: action,
		Time:   timeStr,
	}, true
}

func (m *Manager) GetJob(jobID string) (*SyncJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	j, ok := m.jobs[jobID]
	if !ok || j == nil {
		return nil, fmt.Errorf("job not found")
	}
	cp := *j
	if len(j.LastTransfers) > 0 {
		cp.LastTransfers = append([]TransferEntry(nil), j.LastTransfers...)
	}
	return &cp, nil
}

func (m *Manager) ListJobs() ([]*SyncJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []*SyncJob
	for _, j := range m.jobs {
		if j == nil {
			continue
		}
		cp := *j
		if len(j.LastTransfers) > 0 {
			cp.LastTransfers = append([]TransferEntry(nil), j.LastTransfers...)
		}
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list, nil
}

func (m *Manager) SaveJob(job *SyncJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	job.Schedule = cronutil.NormalizeLegacySchedule(job.Schedule)
	if job.Schedule == "" {
		job.Schedule = "0 2 * * *"
	}
	if err := cronutil.Validate(job.Schedule); err != nil {
		return err
	}
	job.Exclude = SanitizeExcludePatterns(job.Exclude)

	if job.SourcePath != "" && !strings.HasPrefix(job.SourcePath, "/mnt/") {
		candidate := "/mnt/" + strings.TrimPrefix(job.SourcePath, "/")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			job.SourcePath = candidate
		} else if runtime.GOOS == "linux" {
			job.SourcePath = candidate
		}
	}

	if job.RemoteCredential == "" && strings.Contains(job.RemoteTarget, ":") {
		parts := strings.SplitN(job.RemoteTarget, ":", 2)
		job.RemoteCredential = parts[0]
		if job.RemotePath == "" {
			job.RemotePath = parts[1]
		}
	}

	if job.RemotePath != "" && !strings.HasPrefix(job.RemotePath, "/") {
		job.RemotePath = "/" + job.RemotePath
	}

	if job.RemoteCredential != "" {
		sub := strings.TrimPrefix(job.RemotePath, "/")
		job.RemoteTarget = fmt.Sprintf("%s:%s", job.RemoteCredential, sub)
	}

	target := job.GetTarget()
	if target == "" {
		target = job.RemoteTarget
	}
	if job.RemoteCredential == "" && (target == "" || !strings.Contains(target, ":")) {
		return fmt.Errorf("No valid cloud destination specified. Please select a Cloud Credential.")
	}

	if job.ID == "" {
		job.ID = fmt.Sprintf("job-%d", time.Now().UnixNano())
	} else if existing, ok := m.jobs[job.ID]; ok {
		if job.RemoteCredential == "" && existing.RemoteCredential != "" {
			job.RemoteCredential = existing.RemoteCredential
		}
		if job.RemoteTarget == "" && existing.RemoteTarget != "" {
			job.RemoteTarget = existing.RemoteTarget
		}
		if job.RemoteCredential != "" {
			sub := strings.TrimPrefix(job.RemotePath, "/")
			job.RemoteTarget = fmt.Sprintf("%s:%s", job.RemoteCredential, sub)
		}
		if job.LastRun.IsZero() && !existing.LastRun.IsZero() {
			job.LastRun = existing.LastRun
		}
		if job.LastMessage == "" && existing.LastMessage != "" {
			job.LastMessage = existing.LastMessage
		}
		if len(job.LastTransfers) == 0 && len(existing.LastTransfers) > 0 {
			job.LastTransfers = append([]TransferEntry(nil), existing.LastTransfers...)
			job.LastTransferCount = existing.LastTransferCount
		}
		if job.Status == "" || (job.Status == StatusIdle && existing.Status != "") {
			job.Status = existing.Status
		}
		if job.Name == "" {
			job.Name = existing.Name
		}
		if job.Description == "" {
			job.Description = existing.Description
		}
		if job.EncryptionEnabled {
			if job.EncryptionPassword == "" {
				job.EncryptionPassword = existing.EncryptionPassword
			}
			if job.EncryptionSalt == "" {
				job.EncryptionSalt = existing.EncryptionSalt
			}
			if job.FilenameEncryption == "" {
				job.FilenameEncryption = existing.FilenameEncryption
			}
		}
	}
	if job.Status == "" {
		job.Status = StatusIdle
	}

	// Manage task-level crypt remote
	cryptName := fmt.Sprintf("cs_crypt_%s", job.ID)
	if job.EncryptionEnabled {
		if job.EncryptionPassword == "" {
			return fmt.Errorf("encryption password is required when encryption is enabled")
		}
		if job.FilenameEncryption == "" {
			job.FilenameEncryption = "standard"
		}
		underlying := ""
		if job.RemoteCredential != "" {
			underlying = fmt.Sprintf("%s:%s", job.RemoteCredential, strings.TrimPrefix(job.RemotePath, "/"))
		} else if job.RemoteTarget != "" {
			underlying = job.RemoteTarget
		}
		if underlying != "" {
			if err := m.createRemoteLocked(CreateRemoteRequest{
				Name:               cryptName,
				Type:               "crypt",
				Remote:             underlying,
				Password:           job.EncryptionPassword,
				Salt:               job.EncryptionSalt,
				FilenameEncryption: job.FilenameEncryption,
			}); err != nil {
				return fmt.Errorf("failed to create encrypted rclone remote: %w", err)
			}
		}
	} else {
		_ = m.deleteRemoteLocked(cryptName)
	}

	m.jobs[job.ID] = job
	m.saveJobsConfig()
	return nil
}

func (m *Manager) DeleteJob(jobID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if rt, ok := m.running[jobID]; ok {
		if rt.cancel != nil {
			rt.cancel()
		}
		if rt.cmd != nil && rt.cmd.Process != nil {
			_ = rt.cmd.Process.Kill()
		}
		delete(m.running, jobID)
	}

	delete(m.jobs, jobID)
	_ = m.deleteRemoteLocked(fmt.Sprintf("cs_crypt_%s", jobID))
	m.saveJobsConfig()
	return nil
}

func sameCronMinute(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	return a.In(b.Location()).Truncate(time.Minute).Equal(b.Truncate(time.Minute))
}

func (m *Manager) startScheduler() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		now := time.Now()
		m.mu.RLock()
		var jobsToRun []string
		for id, job := range m.jobs {
			if !job.Enabled || job.Status == StatusRunning {
				continue
			}
			if sameCronMinute(job.LastRun, now) {
				continue
			}
			if matchSchedule(job.Schedule, now) {
				jobsToRun = append(jobsToRun, id)
			}
		}
		m.mu.RUnlock()

		for _, id := range jobsToRun {
			_ = m.TriggerJob(id)
		}
	}
}

func matchSchedule(sched string, t time.Time) bool {
	return cronutil.Matches(sched, t)
}

func (m *Manager) saveJobsConfig() {
	_ = os.MkdirAll(filepath.Dir(m.configPath), 0755)
	var list []*SyncJob
	for _, j := range m.jobs {
		list = append(list, j)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		tmpPath := m.configPath + ".tmp"
		if err := os.WriteFile(tmpPath, data, 0600); err == nil {
			_ = os.Rename(tmpPath, m.configPath)
		}
	}
}

func (m *Manager) loadJobsConfig() {
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		return
	}
	var list []*SyncJob
	if err := json.Unmarshal(data, &list); err == nil {
		changed := false
		for _, j := range list {
			if j.Status == StatusRunning {
				j.Status = StatusIdle
				if strings.Contains(j.LastMessage, "in progress") {
					j.LastMessage = "Interrupted by daemon restart"
				}
				changed = true
			}
			j.Schedule = cronutil.NormalizeLegacySchedule(j.Schedule)
			if j.SourcePath != "" && !strings.HasPrefix(j.SourcePath, "/mnt/") {
				candidate := "/mnt/" + strings.TrimPrefix(j.SourcePath, "/")
				if info, err := os.Stat(candidate); err == nil && info.IsDir() {
					j.SourcePath = candidate
					changed = true
				} else if runtime.GOOS == "linux" {
					j.SourcePath = candidate
					changed = true
				}
			}
			if j.RemoteCredential != "" {
				expectedTarget := fmt.Sprintf("%s:%s", j.RemoteCredential, strings.TrimPrefix(j.RemotePath, "/"))
				if j.RemoteTarget != expectedTarget {
					j.RemoteTarget = expectedTarget
					changed = true
				}
			}
			if strings.Contains(j.LastMessage, "No host key validation is being performed") {
				j.LastMessage = summarizeRcloneSuccessOutput(strings.TrimPrefix(j.LastMessage, "Completed: "), false)
				changed = true
			}
			m.jobs[j.ID] = j
		}
		if changed {
			m.saveJobsConfig()
		}
	}
}

// summarizeRcloneSuccessOutput strips noisy SFTP host-key NOTICE lines from rclone output and returns a clean completion message.
func summarizeRcloneSuccessOutput(raw string, dryRun bool) string {
	if dryRun {
		return "Dry run completed successfully"
	}
	var kept []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		lower := strings.ToLower(trim)
		if strings.Contains(lower, "no host key validation is being performed") ||
			strings.Contains(lower, "known_hosts_file") {
			continue
		}
		kept = append(kept, stripRcloneNoticePrefix(trim))
	}
	if len(kept) == 0 {
		return "Completed successfully"
	}

	for i := len(kept) - 1; i >= 0; i-- {
		l := kept[i]
		if (strings.Contains(l, "Transferred:") && (strings.Contains(l, "100%") || strings.Contains(l, "/") || strings.Contains(l, "Bytes"))) ||
			(strings.Contains(l, "ETA") && strings.Contains(l, "/")) {
			clean := strings.TrimPrefix(l, "* ")
			clean = strings.TrimSpace(strings.TrimPrefix(clean, "Transferred:"))
			return "Completed: " + clean
		}
	}

	last := kept[len(kept)-1]
	if strings.HasPrefix(last, "Completed:") {
		return last
	}
	return "Completed: " + last
}

// summarizeRcloneErrorOutput extracts the actual failure message from rclone output,
// discarding lengthy CLI usage/flag lists if rclone failed with a syntax or flag error.
func summarizeRcloneErrorOutput(err error, raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var fatalLines []string
	for _, l := range lines {
		trim := strings.TrimSpace(l)
		if trim == "" || strings.HasPrefix(trim, "Flags:") || strings.HasPrefix(trim, "-") || strings.HasPrefix(trim, "Usage:") {
			continue
		}
		if strings.Contains(trim, "Fatal error:") || strings.Contains(trim, "Error:") || strings.Contains(trim, "Failed to") {
			clean := trim
			if idx := strings.Index(clean, "NOTICE: "); idx != -1 {
				clean = clean[idx+8:]
			}
			fatalLines = append(fatalLines, clean)
		}
	}
	if len(fatalLines) > 0 {
		return fmt.Sprintf("Error: %s", fatalLines[len(fatalLines)-1])
	}
	clean := strings.TrimSpace(raw)
	if len(clean) > 200 {
		clean = clean[:200] + "..."
	}
	if clean != "" {
		return fmt.Sprintf("Error: %v (%s)", err, clean)
	}
	return fmt.Sprintf("Error: %v", err)
}

// ensureSftpKnownHostsInConfigFile ensures all existing [remote] sections with 'type = sftp' in rclone.conf
// include 'known_hosts_file = none' (unless already configured) so rclone does not emit SFTP host-key NOTICE warnings.
func ensureSftpKnownHostsInConfigFile(path string) {
	rcloneFileMu.Lock()
	defer rcloneFileMu.Unlock()

	if path == "" {
		path = "/root/.config/rclone/rclone.conf"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var out []string
	inSection := false
	isSftp := false
	hasKnownHosts := false
	modified := false

	flushSection := func() {
		if inSection && isSftp && !hasKnownHosts {
			// Insert 'known_hosts_file = none' before trailing blank lines of the section
			insertIdx := len(out)
			for insertIdx > 0 && strings.TrimSpace(out[insertIdx-1]) == "" {
				insertIdx--
			}
			out = append(out[:insertIdx], append([]string{"known_hosts_file = none"}, out[insertIdx:]...)...)
			modified = true
		}
	}

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			flushSection()
			inSection = true
			isSftp = false
			hasKnownHosts = false
			out = append(out, line)
			continue
		}
		if inSection && !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, ";") {
			if idx := strings.Index(trim, "="); idx != -1 {
				k := strings.ToLower(strings.TrimSpace(trim[:idx]))
				v := strings.ToLower(strings.TrimSpace(trim[idx+1:]))
				if k == "type" && v == "sftp" {
					isSftp = true
				} else if k == "known_hosts_file" || k == "pubkey" || k == "host_key_algorithms" {
					hasKnownHosts = true
				}
			}
		}
		out = append(out, line)
	}
	flushSection()

	if modified {
		tmpPath := path + ".tmp"
		if err := os.WriteFile(tmpPath, []byte(strings.Join(out, "\n")), 0600); err == nil {
			_ = os.Rename(tmpPath, path)
		}
	}
}

func runCmdTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// FixPermissionsPath repairs file ownership and group permissions for restored files and shares.
// Since rclone runs as root, files restored from cloud otherwise default to root:root (0644),
// causing Windows SMB clients to get "Permission denied by Unix User\root".
func FixPermissionsPath(targetPath string) error {
	if runtime.GOOS != "linux" || targetPath == "" {
		return nil
	}

	cleanPath := filepath.Clean(targetPath)
	if _, err := os.Stat(cleanPath); err != nil {
		return err
	}

	// Capture any PostgreSQL data directories (PG_VERSION) before recursive chown/chmod
	// so their mandatory 0700 permissions and UID:GID ownership are preserved.
	pgDirs := DetectPostgresDataDirs(cleanPath)

	// 1. Detect if targetPath or any parent has an existing non-root owner
	primaryOwner := ""
	for p := cleanPath; p != "" && p != "/" && p != "/mnt"; p = filepath.Dir(p) {
		out, err := runCmdTimeout(5*time.Second, "stat", "-c", "%u %U", p)
		if err == nil {
			parts := strings.Fields(strings.TrimSpace(string(out)))
			if len(parts) >= 2 {
				uidStr := parts[0]
				userName := parts[1]
				if uid, errAtoi := strconv.Atoi(uidStr); errAtoi == nil && uid >= 1000 && userName != "UNKNOWN" {
					primaryOwner = userName
					break
				}
			}
		}
	}

	// 2. If no non-root owner found, check Samba share configs (/etc/samba/nas-shares.conf, conf.d/*.conf, smb.conf)
	if primaryOwner == "" {
		primaryOwner = findShareUserForPath(cleanPath)
	}

	// 3. If still not found, check members of group 'nasusers' or /etc/passwd
	if primaryOwner == "" {
		primaryOwner = findFirstNasUser()
	}

	// 4. Apply ownership: primaryOwner:nasusers if found, else root:nasusers
	if primaryOwner != "" {
		_, _ = runCmdTimeout(30*time.Second, "chown", "-R", primaryOwner+":nasusers", cleanPath)
	} else {
		_, _ = runCmdTimeout(30*time.Second, "chgrp", "-R", "nasusers", cleanPath)
	}

	// 4.5 Lift restrictive ZFS ACLs on the underlying dataset (not the entire pool) if applicable
	if strings.HasPrefix(filepath.ToSlash(cleanPath), "/mnt/") {
		if dsName := resolveZfsDatasetForPath(cleanPath); dsName != "" {
			_, _ = runCmdTimeout(5*time.Second, "zfs", "set", "acltype=posix", dsName)
			_, _ = runCmdTimeout(5*time.Second, "zfs", "set", "aclmode=discard", dsName)
			_, _ = runCmdTimeout(5*time.Second, "zfs", "set", "aclinherit=passthrough", dsName)
		}
	}

	// 5. Ensure group-writable permissions (ug+rwX,o-w) and setgid bit on directories (2775)
	_, _ = runCmdTimeout(30*time.Second, "chmod", "-R", "ug+rwX,o-w", cleanPath)
	_, _ = runCmdTimeout(30*time.Second, "find", cleanPath, "-type", "d", "-exec", "chmod", "2775", "{}", "+")

	// 5.5 Restore mandatory 0700 permissions and ownership on any PostgreSQL data directories
	RestorePostgresDataDirs(pgDirs)

	// 6. Touch directory and notify both Samba and NFS kernel server so clients immediately invalidate directory caches
	_, _ = runCmdTimeout(5*time.Second, "touch", cleanPath)
	_, _ = runCmdTimeout(10*time.Second, "exportfs", "-ra")
	_, _ = runCmdTimeout(5*time.Second, "smbcontrol", "all", "reload-config")

	return nil
}

// PostgresDirState records a PostgreSQL data directory (identified by PG_VERSION)
// so that recursive share/restore permission fixes do not corrupt its mandatory 0700 permissions.
type PostgresDirState struct {
	Path      string
	OwnerSpec string
}

// DetectPostgresDataDirs scans rootPath up to 3 levels deep for PostgreSQL cluster directories
// (directories containing a PG_VERSION file) and captures their pre-existing UID:GID owner.
func DetectPostgresDataDirs(rootPath string) []PostgresDirState {
	cleanRoot := filepath.Clean(rootPath)
	info, err := os.Stat(cleanRoot)
	if err != nil || !info.IsDir() {
		return nil
	}

	var results []PostgresDirState
	var scan func(dir string, depth int)
	scan = func(dir string, depth int) {
		if depth > 3 {
			return
		}
		pgVerPath := filepath.Join(dir, "PG_VERSION")
		if st, err := os.Stat(pgVerPath); err == nil && !st.IsDir() {
			ownerSpec := "70:70"
			if runtime.GOOS == "linux" {
				if out, err := exec.Command("stat", "-c", "%u:%g", dir).Output(); err == nil {
					spec := strings.TrimSpace(string(out))
					if spec != "" && !strings.HasPrefix(spec, "0:") {
						ownerSpec = spec
					}
				}
			}
			results = append(results, PostgresDirState{
				Path:      dir,
				OwnerSpec: ownerSpec,
			})
			return
		}
		if depth == 3 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if name == ".zfs" || name == ".git" {
				continue
			}
			scan(filepath.Join(dir, name), depth+1)
		}
	}

	scan(cleanRoot, 0)
	return results
}

// RestorePostgresDataDirs re-applies strict 0700 (u=rwX,go=) permissions and original ownership
// to any PostgreSQL data directories discovered under a restored or shared path.
func RestorePostgresDataDirs(dirs []PostgresDirState) {
	for _, pg := range dirs {
		if pg.Path == "" {
			continue
		}
		_ = os.Chmod(pg.Path, 0700)
		if runtime.GOOS == "linux" {
			owner := pg.OwnerSpec
			if owner == "" {
				owner = "70:70"
			}
			_ = exec.Command("chown", "-R", owner, pg.Path).Run()
			_ = exec.Command("chmod", "-R", "u=rwX,go=", pg.Path).Run()
			_ = exec.Command("chmod", "0700", pg.Path).Run()
		}
	}
}

// resolveZfsDatasetForPath walks from the most specific relative path under /mnt/<pool>/...
// up to the pool name and returns the deepest existing ZFS dataset so ACL changes apply only to that dataset.
func resolveZfsDatasetForPath(targetPath string) string {
	slashPath := strings.TrimRight(filepath.ToSlash(filepath.Clean(targetPath)), "/")
	if !strings.HasPrefix(slashPath, "/mnt/") {
		return ""
	}
	rel := strings.Trim(strings.TrimPrefix(slashPath, "/mnt/"), "/")
	if rel == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	for i := len(parts); i >= 1; i-- {
		candidate := strings.Join(parts[:i], "/")
		if runtime.GOOS == "linux" {
			if err := exec.Command("zfs", "list", "-H", "-o", "name", candidate).Run(); err == nil {
				return candidate
			}
		}
	}
	return parts[0]
}

func findShareUserForPath(targetPath string) string {
	var files []string
	files = append(files, "/etc/samba/nas-shares.conf")
	if confMatches, err := filepath.Glob("/etc/samba/conf.d/*.conf"); err == nil {
		sort.Strings(confMatches)
		files = append(files, confMatches...)
	}
	files = append(files, "/etc/samba/smb.conf")
	return findShareUserInConfigs(targetPath, files)
}

func findShareUserInConfigs(targetPath string, files []string) string {
	cleanTarget := filepath.ToSlash(filepath.Clean(targetPath))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var currentPath string
		var currentUsers []string
		checkMatch := func() string {
			if currentPath != "" && (currentPath == cleanTarget || strings.HasPrefix(cleanTarget, currentPath+"/")) {
				for _, u := range currentUsers {
					if u != "" && !strings.HasPrefix(u, "@") && u != "root" && u != "nobody" {
						return u
					}
				}
			}
			return ""
		}

		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				if found := checkMatch(); found != "" {
					return found
				}
				currentPath = ""
				currentUsers = nil
				continue
			}

			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				k := strings.ToLower(strings.TrimSpace(parts[0]))
				v := strings.TrimSpace(parts[1])
				if k == "path" {
					currentPath = filepath.ToSlash(filepath.Clean(v))
				} else if k == "valid users" || k == "force user" {
					for _, item := range strings.Fields(v) {
						cleanItem := strings.Trim(item, ",;")
						if cleanItem != "" {
							currentUsers = append(currentUsers, cleanItem)
						}
					}
				}
			}
		}
		if found := checkMatch(); found != "" {
			return found
		}
	}
	return ""
}

func findFirstNasUser() string {
	data, err := os.ReadFile("/etc/group")
	if err == nil {
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "nasusers:") {
				parts := strings.Split(line, ":")
				if len(parts) >= 4 {
					members := strings.Split(parts[3], ",")
					for _, m := range members {
						m = strings.TrimSpace(m)
						if m != "" && m != "root" {
							return m
						}
					}
				}
			}
		}
	}

	pData, pErr := os.ReadFile("/etc/passwd")
	if pErr == nil {
		pScanner := bufio.NewScanner(bytes.NewReader(pData))
		for pScanner.Scan() {
			line := strings.TrimSpace(pScanner.Text())
			parts := strings.Split(line, ":")
			if len(parts) >= 3 {
				uName := parts[0]
				if uid, err := strconv.Atoi(parts[2]); err == nil && uid >= 1000 && uid < 65534 {
					return uName
				}
			}
		}
	}
	return ""
}
