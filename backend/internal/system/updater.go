package system

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultGithubRepo  = "MrCoopa/Debian-NAS"
	defaultGithubBranch = "main"
	defaultRepoDir     = "/opt/debian-nas"
	defaultBinaryPath  = "/opt/debian-nas/bin/nasd"
	defaultServiceName = "nasd.service"
	dailyCheckInterval = 24 * time.Hour
)

// UpdateCommit summarizes a GitHub commit included in an available update.
type UpdateCommit struct {
	SHA     string `json:"sha"`
	Short   string `json:"short"`
	Message string `json:"message"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

// UpdateStatus describes the current local version, GitHub remote version, and update progress.
type UpdateStatus struct {
	Repo             string         `json:"repo"`
	Branch           string         `json:"branch"`
	RepoDir          string         `json:"repo_dir"`
	CurrentCommit    string         `json:"current_commit"`
	CurrentShort     string         `json:"current_short"`
	CurrentMessage   string         `json:"current_message"`
	CurrentDate      string         `json:"current_date"`
	LatestCommit     string         `json:"latest_commit"`
	LatestShort      string         `json:"latest_short"`
	LatestMessage    string         `json:"latest_message"`
	LatestDate       string         `json:"latest_date"`
	UpdateAvailable  bool           `json:"update_available"`
	CommitsBehind    int            `json:"commits_behind"`
	PendingCommits   []UpdateCommit `json:"pending_commits"`
	State            string         `json:"state"` // "IDLE", "CHECKING", "UP_TO_DATE", "UPDATE_AVAILABLE", "INSTALLING", "RESTARTING", "ERROR"
	StepMessage      string         `json:"step_message"`
	LastError        string         `json:"last_error"`
	InstallLog       string         `json:"install_log"`
	LastCheckedAt    time.Time      `json:"last_checked_at"`
	NextCheckAt      time.Time      `json:"next_check_at"`
	LastInstalledAt  time.Time      `json:"last_installed_at"`
	AutoCheckEnabled bool           `json:"auto_check_enabled"`
}

// GetLastCheckedText returns a formatted timestamp or "Never" if not yet checked.
func (u UpdateStatus) GetLastCheckedText() string {
	if u.LastCheckedAt.IsZero() {
		return "Never"
	}
	return u.LastCheckedAt.Format("2006-01-02 15:04:05")
}

// GetNextCheckText returns a formatted timestamp for the next scheduled daily check.
func (u UpdateStatus) GetNextCheckText() string {
	if u.NextCheckAt.IsZero() {
		return "Within 24 hours"
	}
	return u.NextCheckAt.Format("2006-01-02 15:04")
}

type githubCommitResp struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

type githubCompareResp struct {
	AheadBy int                `json:"ahead_by"`
	Commits []githubCommitResp `json:"commits"`
}

// UpdateManager checks GitHub once per day for new commits and can apply updates atomically.
type UpdateManager struct {
	mu                sync.RWMutex
	mockMode          bool
	repo              string
	branch            string
	repoDir           string
	binaryPath        string
	serviceName       string
	statePath         string
	status            UpdateStatus
	httpClient        *http.Client
	onUpdateAvailable func(status UpdateStatus)
	lastNotifiedSHA   string

	// Test / override hooks
	runGitFn    func(ctx context.Context, dir string, args ...string) (string, error)
	buildAndRun func(ctx context.Context) error
	fetchRemote func(ctx context.Context, localSHA string) (latest githubCommitResp, behind int, commits []UpdateCommit, err error)
}

func detectBinaryPath() string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		if resolved, err2 := filepath.EvalSymlinks(exe); err2 == nil && resolved != "" {
			exe = resolved
		}
		if filepath.Base(exe) == "nasd" {
			return exe
		}
	}
	return defaultBinaryPath
}

// NewUpdateManager initializes the GitHub update checker and starts the daily background check loop.
func NewUpdateManager(mockMode bool) *UpdateManager {
	repoDir := detectRepoDir()
	statePath := "/etc/nas/update_state.json"
	if mockMode {
		statePath = ""
	}
	um := &UpdateManager{
		mockMode:    mockMode || runtime.GOOS != "linux",
		repo:        defaultGithubRepo,
		branch:      defaultGithubBranch,
		repoDir:     repoDir,
		binaryPath:  detectBinaryPath(),
		serviceName: defaultServiceName,
		statePath:   statePath,
		httpClient:  &http.Client{Timeout: 15 * time.Second},
		status: UpdateStatus{
			Repo:             defaultGithubRepo,
			Branch:           defaultGithubBranch,
			RepoDir:          repoDir,
			State:            "IDLE",
			StepMessage:      "Waiting for update check",
			AutoCheckEnabled: true,
		},
	}
	um.runGitFn = defaultRunGit
	um.fetchRemote = um.defaultFetchGithubRemote
	um.buildAndRun = um.defaultBuildAndRestart

	if um.mockMode {
		um.status.CurrentCommit = "86db2ac000000000000000000000000000000000"
		um.status.CurrentShort = "86db2ac"
		um.status.CurrentMessage = "feat(notifications): add Notifications sidebar tab with Email (SMTP) and Pushover channels"
		um.status.CurrentDate = time.Now().Format("2006-01-02 15:04")
		um.status.LatestCommit = um.status.CurrentCommit
		um.status.LatestShort = um.status.CurrentShort
		um.status.LatestMessage = um.status.CurrentMessage
		um.status.LatestDate = um.status.CurrentDate
		um.status.State = "UP_TO_DATE"
		um.status.StepMessage = "DebianNAS is up to date"
		um.status.LastCheckedAt = time.Now()
		um.status.NextCheckAt = time.Now().Add(dailyCheckInterval)
	} else {
		um.refreshLocalCommitLocked()
		um.loadStateLocked()
		go um.dailyLoop()
	}

	return um
}

func detectRepoDir() string {
	candidates := []string{defaultRepoDir}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, cwd, filepath.Dir(cwd))
	}
	for _, c := range candidates {
		if st, err := os.Stat(filepath.Join(c, ".git")); err == nil && st.IsDir() {
			return c
		}
	}
	return defaultRepoDir
}

// SetOnUpdateAvailable registers a callback invoked once per newly discovered remote commit.
func (m *UpdateManager) SetOnUpdateAvailable(fn func(status UpdateStatus)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onUpdateAvailable = fn
}

// GetStatus returns a snapshot copy of the current UpdateStatus.
func (m *UpdateManager) GetStatus() UpdateStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := m.status
	if len(m.status.PendingCommits) > 0 {
		cp.PendingCommits = make([]UpdateCommit, len(m.status.PendingCommits))
		copy(cp.PendingCommits, m.status.PendingCommits)
	}
	return cp
}

func (m *UpdateManager) dailyLoop() {
	// Wait briefly after daemon startup so network interfaces and ZFS mounts settle,
	// then run an initial check if none was performed in the last 24 hours.
	select {
	case <-time.After(20 * time.Second):
	}

	m.mu.RLock()
	lastCheck := m.status.LastCheckedAt
	m.mu.RUnlock()
	if lastCheck.IsZero() || time.Since(lastCheck) >= dailyCheckInterval {
		_, _ = m.CheckForUpdates()
	}

	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for now := range ticker.C {
		m.mu.RLock()
		last := m.status.LastCheckedAt
		state := m.status.State
		auto := m.status.AutoCheckEnabled
		m.mu.RUnlock()
		if !auto || state == "INSTALLING" || state == "RESTARTING" {
			continue
		}
		if last.IsZero() || now.Sub(last) >= dailyCheckInterval {
			_, _ = m.CheckForUpdates()
		}
	}
}

func (m *UpdateManager) refreshLocalCommitLocked() {
	if m.runGitFn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if sha, err := m.runGitFn(ctx, m.repoDir, "rev-parse", "HEAD"); err == nil && strings.TrimSpace(sha) != "" {
		s := strings.TrimSpace(sha)
		m.status.CurrentCommit = s
		if len(s) >= 7 {
			m.status.CurrentShort = s[:7]
		} else {
			m.status.CurrentShort = s
		}
	}
	if info, err := m.runGitFn(ctx, m.repoDir, "log", "-1", "--format=%s%n%ci"); err == nil {
		lines := strings.SplitN(strings.TrimSpace(info), "\n", 2)
		if len(lines) >= 1 && lines[0] != "" {
			m.status.CurrentMessage = strings.TrimSpace(lines[0])
		}
		if len(lines) >= 2 && lines[1] != "" {
			m.status.CurrentDate = strings.TrimSpace(lines[1])
		}
	}
}

// CheckForUpdates queries GitHub for the latest commit on the configured branch and compares with local HEAD.
func (m *UpdateManager) CheckForUpdates() (UpdateStatus, error) {
	m.mu.Lock()
	if m.status.State == "INSTALLING" || m.status.State == "RESTARTING" {
		st := m.status
		m.mu.Unlock()
		return st, fmt.Errorf("update installation already in progress")
	}
	if m.status.State == "CHECKING" {
		st := m.status
		m.mu.Unlock()
		return st, fmt.Errorf("update check already in progress")
	}
	if !m.mockMode {
		m.refreshLocalCommitLocked()
	}
	localSHA := m.status.CurrentCommit
	localMsg := m.status.CurrentMessage
	repoDir := m.repoDir
	branch := m.branch
	runGit := m.runGitFn
	fetchFn := m.fetchRemote
	isMock := m.mockMode
	m.status.State = "CHECKING"
	m.status.StepMessage = "Checking GitHub for updates..."
	m.status.LastError = ""
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var latest githubCommitResp
	var behind int
	var commits []UpdateCommit
	var err error

	if isMock && fetchFn == nil {
		latest = githubCommitResp{SHA: localSHA}
		latest.Commit.Message = localMsg
		latest.Commit.Author.Date = time.Now()
	} else {
		latest, behind, commits, err = fetchFn(ctx, localSHA)
	}

	latestSHA := strings.TrimSpace(latest.SHA)
	isAvail := err == nil && latestSHA != "" && localSHA != "" && !strings.EqualFold(latestSHA, localSHA)
	// Run git ancestor check OUTSIDE m.mu.Lock() so we never hold the mutex over network/git calls.
	if isAvail && len(commits) == 0 && behind == 0 && !isMock && runGit != nil {
		gCtx, gCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = runGit(gCtx, repoDir, "fetch", "origin", branch)
		if _, ancErr := runGit(gCtx, repoDir, "merge-base", "--is-ancestor", latestSHA, "HEAD"); ancErr == nil {
			isAvail = false
		}
		gCancel()
	}

	now := time.Now()
	m.mu.Lock()
	// Do not clobber an installation that started while CheckForUpdates was in flight!
	if m.status.State == "INSTALLING" || m.status.State == "RESTARTING" {
		st := m.status
		m.mu.Unlock()
		return st, nil
	}
	m.status.LastCheckedAt = now
	m.status.NextCheckAt = now.Add(dailyCheckInterval)

	if err != nil {
		m.status.State = "ERROR"
		m.status.LastError = err.Error()
		m.status.StepMessage = "Update check failed"
		_ = m.saveStateLocked()
		st := m.status
		m.mu.Unlock()
		return st, err
	}

	m.status.LatestCommit = latestSHA
	if len(m.status.LatestCommit) >= 7 {
		m.status.LatestShort = m.status.LatestCommit[:7]
	} else {
		m.status.LatestShort = m.status.LatestCommit
	}
	if msgLines := strings.SplitN(strings.TrimSpace(latest.Commit.Message), "\n", 2); len(msgLines) > 0 {
		m.status.LatestMessage = strings.TrimSpace(msgLines[0])
	}
	if !latest.Commit.Author.Date.IsZero() {
		m.status.LatestDate = latest.Commit.Author.Date.Local().Format("2006-01-02 15:04")
	}
	m.status.PendingCommits = commits
	m.status.CommitsBehind = behind

	m.status.UpdateAvailable = isAvail
	var notifyCb func(UpdateStatus)
	var notifyStatus UpdateStatus
	if isAvail {
		m.status.State = "UPDATE_AVAILABLE"
		if behind > 0 {
			m.status.StepMessage = fmt.Sprintf("Update available (%d new commit(s))", behind)
		} else {
			m.status.StepMessage = fmt.Sprintf("Update available (%s)", m.status.LatestShort)
		}
		if m.onUpdateAvailable != nil && m.lastNotifiedSHA != m.status.LatestCommit {
			m.lastNotifiedSHA = m.status.LatestCommit
			notifyCb = m.onUpdateAvailable
			notifyStatus = m.status
		}
	} else {
		m.status.State = "UP_TO_DATE"
		m.status.StepMessage = "DebianNAS is running the latest version"
		m.status.CommitsBehind = 0
		m.status.PendingCommits = nil
	}

	_ = m.saveStateLocked()
	st := m.status
	m.mu.Unlock()

	if notifyCb != nil {
		notifyCb(notifyStatus)
	}
	return st, nil
}

// InstallUpdate pulls the latest commits from GitHub, rebuilds nasd atomically, and schedules a systemd service restart.
func (m *UpdateManager) InstallUpdate() error {
	m.mu.Lock()
	if m.status.State == "INSTALLING" || m.status.State == "RESTARTING" {
		m.mu.Unlock()
		return fmt.Errorf("update installation is already running")
	}
	m.status.State = "INSTALLING"
	m.status.LastError = ""
	m.status.InstallLog = fmt.Sprintf("[%s] Starting update from GitHub (%s/%s)...\n", time.Now().Format("15:04:05"), m.repo, m.branch)
	m.status.StepMessage = "Pulling latest changes from GitHub..."
	m.mu.Unlock()

	go m.executeInstall()
	return nil
}

func (m *UpdateManager) appendInstallLog(stepMsg, logLine string) {
	m.mu.Lock()
	if stepMsg != "" {
		m.status.StepMessage = stepMsg
	}
	if logLine != "" {
		m.status.InstallLog += fmt.Sprintf("[%s] %s\n", time.Now().Format("15:04:05"), strings.TrimSpace(logLine))
	}
	m.mu.Unlock()
}

func (m *UpdateManager) executeInstall() {
	if m.mockMode {
		time.Sleep(150 * time.Millisecond)
		m.appendInstallLog("Pulling commits from GitHub...", "git pull --ff-only origin main -> Already updated (mock)")
		m.appendInstallLog("Building nasd binary...", "CGO_ENABLED=0 go build -> OK (mock)")
		m.mu.Lock()
		if m.status.LatestCommit != "" {
			m.status.CurrentCommit = m.status.LatestCommit
			m.status.CurrentShort = m.status.LatestShort
			m.status.CurrentMessage = m.status.LatestMessage
		}
		m.status.UpdateAvailable = false
		m.status.CommitsBehind = 0
		m.status.PendingCommits = nil
		m.status.State = "UP_TO_DATE"
		m.status.StepMessage = "Update installed successfully (Mock Mode)"
		m.status.LastInstalledAt = time.Now()
		_ = m.saveStateLocked()
		m.mu.Unlock()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Save previous HEAD SHA so we can roll back git if compilation fails.
	prevSHA, _ := m.runGitFn(ctx, m.repoDir, "rev-parse", "HEAD")
	prevSHA = strings.TrimSpace(prevSHA)

	// 1. Fetch and fast-forward pull from GitHub
	m.appendInstallLog("Fetching updates from GitHub...", "Running git fetch origin "+m.branch)
	if out, err := m.runGitFn(ctx, m.repoDir, "fetch", "origin", m.branch); err != nil {
		m.failInstall("git fetch failed: " + err.Error() + " (" + out + ")")
		return
	}
	m.appendInstallLog("Applying repository updates...", "Running git pull --ff-only origin "+m.branch)
	pullOut, err := m.runGitFn(ctx, m.repoDir, "pull", "--ff-only", "origin", m.branch)
	if err != nil {
		m.failInstall("git pull failed: " + err.Error() + " (" + pullOut + ")")
		return
	}
	if pullOut != "" {
		m.appendInstallLog("", pullOut)
	}

	// 2. Build binary atomically before marking commit updated; roll back git HEAD if build fails.
	m.appendInstallLog("Compiling new nasd binary (this takes ~10-20s)...", "Building "+m.binaryPath)
	if err := m.buildAndRun(ctx); err != nil {
		if prevSHA != "" {
			_, _ = m.runGitFn(ctx, m.repoDir, "reset", "--hard", prevSHA)
		}
		m.mu.Lock()
		m.refreshLocalCommitLocked()
		m.mu.Unlock()
		m.failInstall(err.Error())
		return
	}

	m.mu.Lock()
	m.refreshLocalCommitLocked()
	m.status.UpdateAvailable = false
	m.status.CommitsBehind = 0
	m.status.PendingCommits = nil
	m.status.State = "RESTARTING"
	m.status.StepMessage = "Build succeeded! Restarting nasd.service..."
	m.status.LastInstalledAt = time.Now()
	m.status.InstallLog += fmt.Sprintf("[%s] Build succeeded! Restarting %s...\n", time.Now().Format("15:04:05"), m.serviceName)
	_ = m.saveStateLocked()
	m.mu.Unlock()

	// Trigger systemd restart slightly deferred so the UI poll reads RESTARTING cleanly
	go func(svc string) {
		time.Sleep(1200 * time.Millisecond)
		rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rCancel()
		if out, err := exec.CommandContext(rCtx, "systemctl", "restart", svc).CombinedOutput(); err != nil {
			m.failInstall(fmt.Sprintf("systemctl restart %s failed: %v (%s)", svc, err, strings.TrimSpace(string(out))))
		}
	}(m.serviceName)
}

func (m *UpdateManager) failInstall(errMsg string) {
	log.Printf("[UPDATER] Update install failed: %s", errMsg)
	m.mu.Lock()
	m.status.State = "ERROR"
	m.status.LastError = errMsg
	m.status.StepMessage = "Update installation failed"
	m.status.InstallLog += fmt.Sprintf("[%s] ERROR: %s\n", time.Now().Format("15:04:05"), errMsg)
	_ = m.saveStateLocked()
	m.mu.Unlock()
}

func defaultRunGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (m *UpdateManager) defaultBuildAndRestart(ctx context.Context) error {
	backendDir := filepath.Join(m.repoDir, "backend")
	tmpBin := m.binaryPath + ".new"
	if err := os.MkdirAll(filepath.Dir(m.binaryPath), 0755); err != nil {
		return fmt.Errorf("failed to prepare binary dir: %w", err)
	}

	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags=-s -w", "-o", tmpBin, "./cmd/nasd")
	buildCmd.Dir = backendDir
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		_ = os.Remove(tmpBin)
		return fmt.Errorf("go build failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if err := os.Chmod(tmpBin, 0755); err != nil {
		_ = os.Remove(tmpBin)
		return fmt.Errorf("chmod binary failed: %w", err)
	}
	if err := os.Rename(tmpBin, m.binaryPath); err != nil {
		_ = os.Remove(tmpBin)
		return fmt.Errorf("atomic binary replace failed: %w", err)
	}
	return nil
}

func (m *UpdateManager) defaultFetchGithubRemote(ctx context.Context, localSHA string) (githubCommitResp, int, []UpdateCommit, error) {
	if m.mockMode {
		return githubCommitResp{
			SHA: localSHA,
		}, 0, nil, nil
	}

	commitURL := fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", m.repo, m.branch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, commitURL, nil)
	if err != nil {
		return githubCommitResp{}, 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "DebianNAS-Updater/1.0")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return githubCommitResp{}, 0, nil, fmt.Errorf("GitHub API unreachable: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return githubCommitResp{}, 0, nil, fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var latest githubCommitResp
	if err := json.Unmarshal(body, &latest); err != nil {
		return githubCommitResp{}, 0, nil, fmt.Errorf("invalid GitHub API response: %w", err)
	}

	var pending []UpdateCommit
	behind := 0
	if localSHA != "" && latest.SHA != "" && !strings.EqualFold(localSHA, latest.SHA) {
		cmpURL := fmt.Sprintf("https://api.github.com/repos/%s/compare/%s...%s", m.repo, localSHA, m.branch)
		cmpReq, cmpErr := http.NewRequestWithContext(ctx, http.MethodGet, cmpURL, nil)
		if cmpErr == nil {
			cmpReq.Header.Set("Accept", "application/vnd.github.v3+json")
			cmpReq.Header.Set("User-Agent", "DebianNAS-Updater/1.0")
			if cmpResp, err := m.httpClient.Do(cmpReq); err == nil {
				defer cmpResp.Body.Close()
				if cmpResp.StatusCode == http.StatusOK {
					var cmp githubCompareResp
					if cmpBody, err := io.ReadAll(io.LimitReader(cmpResp.Body, 4*1024*1024)); err == nil && json.Unmarshal(cmpBody, &cmp) == nil {
						behind = cmp.AheadBy
						// Show newest commits first (max 15)
						for i := len(cmp.Commits) - 1; i >= 0 && len(pending) < 15; i-- {
							c := cmp.Commits[i]
							short := c.SHA
							if len(short) > 7 {
								short = short[:7]
							}
							firstLine := strings.SplitN(strings.TrimSpace(c.Commit.Message), "\n", 2)[0]
							dateStr := ""
							if !c.Commit.Author.Date.IsZero() {
								dateStr = c.Commit.Author.Date.Local().Format("2006-01-02 15:04")
							}
							pending = append(pending, UpdateCommit{
								SHA:     c.SHA,
								Short:   short,
								Message: firstLine,
								Author:  c.Commit.Author.Name,
								Date:    dateStr,
							})
						}
					}
				}
			}
		}
		// Fallback to lightweight /commits list if /compare diff exceeded size or failed
		if len(pending) == 0 {
			listURL := fmt.Sprintf("https://api.github.com/repos/%s/commits?sha=%s&per_page=15", m.repo, m.branch)
			if lReq, lErr := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil); lErr == nil {
				lReq.Header.Set("Accept", "application/vnd.github.v3+json")
				lReq.Header.Set("User-Agent", "DebianNAS-Updater/1.0")
				if lResp, err := m.httpClient.Do(lReq); err == nil {
					defer lResp.Body.Close()
					if lResp.StatusCode == http.StatusOK {
						var list []githubCommitResp
						if lBody, err := io.ReadAll(io.LimitReader(lResp.Body, 512*1024)); err == nil && json.Unmarshal(lBody, &list) == nil {
							for _, c := range list {
								if strings.EqualFold(c.SHA, localSHA) {
									break
								}
								short := c.SHA
								if len(short) > 7 {
									short = short[:7]
								}
								firstLine := strings.SplitN(strings.TrimSpace(c.Commit.Message), "\n", 2)[0]
								dateStr := ""
								if !c.Commit.Author.Date.IsZero() {
									dateStr = c.Commit.Author.Date.Local().Format("2006-01-02 15:04")
								}
								pending = append(pending, UpdateCommit{
									SHA:     c.SHA,
									Short:   short,
									Message: firstLine,
									Author:  c.Commit.Author.Name,
									Date:    dateStr,
								})
							}
							if behind == 0 {
								behind = len(pending)
							}
						}
					}
				}
			}
		}
	}

	return latest, behind, pending, nil
}

func (m *UpdateManager) loadStateLocked() {
	if m.statePath == "" {
		return
	}
	data, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var saved UpdateStatus
	if err := json.Unmarshal(data, &saved); err == nil {
		m.status.LastCheckedAt = saved.LastCheckedAt
		m.status.NextCheckAt = saved.NextCheckAt
		m.status.LastInstalledAt = saved.LastInstalledAt
		m.status.LatestCommit = saved.LatestCommit
		m.status.LatestShort = saved.LatestShort
		m.status.LatestMessage = saved.LatestMessage
		m.status.LatestDate = saved.LatestDate

		// If the running HEAD already matches the previously found remote commit (e.g. after restart following an update), mark up to date.
		if m.status.CurrentCommit != "" && m.status.LatestCommit != "" && strings.EqualFold(m.status.CurrentCommit, m.status.LatestCommit) {
			m.status.UpdateAvailable = false
			m.status.CommitsBehind = 0
			m.status.PendingCommits = nil
			m.status.State = "UP_TO_DATE"
			m.status.StepMessage = "DebianNAS is running the latest version"
			return
		}

		m.status.UpdateAvailable = saved.UpdateAvailable
		m.status.CommitsBehind = saved.CommitsBehind
		m.status.PendingCommits = saved.PendingCommits
		if saved.UpdateAvailable {
			m.status.State = "UPDATE_AVAILABLE"
			m.status.StepMessage = fmt.Sprintf("Update available (%s)", saved.LatestShort)
		} else if !saved.LastCheckedAt.IsZero() {
			m.status.State = "UP_TO_DATE"
			m.status.StepMessage = "DebianNAS is running the latest version"
		}
	}
}

func (m *UpdateManager) saveStateLocked() error {
	if m.statePath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.status, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.statePath, data, 0600)
}
