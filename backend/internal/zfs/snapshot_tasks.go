package zfs

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"debian-nas/internal/cronutil"
	"debian-nas/internal/validate"
)

const defaultSnapshotTasksPath = "/etc/nas/snapshot_tasks.json"

// SnapshotTask represents a TrueNAS-style Periodic Snapshot Task for a ZFS dataset.
type SnapshotTask struct {
	ID               string    `json:"id"`
	Dataset          string    `json:"dataset"`
	Recursive        bool      `json:"recursive"`
	Exclude          []string  `json:"exclude,omitempty"`
	LifetimeValue    int       `json:"lifetime_value"`
	LifetimeUnit     string    `json:"lifetime_unit"`
	NamingSchema     string    `json:"naming_schema"`
	Schedule         string    `json:"schedule"`
	FrequencyText    string    `json:"frequency_text,omitempty"`
	NextRunText      string    `json:"next_run_text,omitempty"`
	LastRunText      string    `json:"last_run_text,omitempty"`
	Enabled          bool      `json:"enabled"`
	State            string    `json:"state"`
	LastRun          time.Time `json:"last_run"`
	LastMessage      string    `json:"last_message,omitempty"`
	SnapshotsCreated int       `json:"snapshots_created"`
}

func generateTaskID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("snaptask_%d", time.Now().UnixNano())
	}
	return "snaptask_" + hex.EncodeToString(b)
}

func normalizeLifetimeUnit(unit string) (string, error) {
	u := strings.ToLower(strings.TrimSpace(unit))
	switch u {
	case "", "week", "weeks", "week(s)":
		return "week(s)", nil
	case "hour", "hours", "hour(s)":
		return "hour(s)", nil
	case "day", "days", "day(s)":
		return "day(s)", nil
	case "month", "months", "month(s)":
		return "month(s)", nil
	case "year", "years", "year(s)":
		return "year(s)", nil
	default:
		return "", fmt.Errorf("invalid lifetime unit '%s'", unit)
	}
}

const maxRetentionYears = 100

// retentionCutoff returns the exact expiration timestamp (now - lifetime) using calendar arithmetic
// so large retention values (e.g. 300+ years) can never overflow int64 time.Duration.
func (t *SnapshotTask) retentionCutoff(now time.Time) time.Time {
	val := t.LifetimeValue
	if val <= 0 {
		val = 2
	}
	earliest := now.AddDate(-maxRetentionYears, 0, 0)
	var cutoff time.Time
	switch t.LifetimeUnit {
	case "hour(s)":
		if val > maxRetentionYears*365*24 {
			return earliest
		}
		cutoff = now.Add(-time.Duration(val) * time.Hour)
	case "day(s)":
		if val > maxRetentionYears*365 {
			return earliest
		}
		cutoff = now.AddDate(0, 0, -val)
	case "month(s)":
		if val > maxRetentionYears*12 {
			return earliest
		}
		cutoff = now.AddDate(0, -val, 0)
	case "year(s)":
		if val > maxRetentionYears {
			return earliest
		}
		cutoff = now.AddDate(-val, 0, 0)
	default: // week(s)
		if val > maxRetentionYears*52 {
			return earliest
		}
		cutoff = now.AddDate(0, 0, -val*7)
	}
	if cutoff.Before(earliest) {
		return earliest
	}
	return cutoff
}

// expandNamingSchema converts strftime tokens into a ZFS-compatible snapshot name.
func expandNamingSchema(schema string, at time.Time) string {
	s := strings.TrimSpace(schema)
	if s == "" {
		s = "auto-%Y-%m-%d_%H-%M"
	}
	replacer := strings.NewReplacer(
		"%Y", at.Format("2006"),
		"%y", at.Format("06"),
		"%m", at.Format("01"),
		"%d", at.Format("02"),
		"%H", at.Format("15"),
		"%M", at.Format("04"),
		"%S", at.Format("05"),
	)
	return replacer.Replace(s)
}

func namingSchemaPrefix(schema string) string {
	s := strings.TrimSpace(schema)
	if s == "" {
		return "auto-"
	}
	if idx := strings.Index(s, "%"); idx >= 0 {
		return s[:idx]
	}
	return s
}

// matchesNamingSchema verifies that shortName (the portion after '@') matches the task's
// strftime naming schema (including when the schema starts with '%' such as '%Y-%m-%d_daily'),
// preventing pruning from ever deleting unrelated manual snapshots.
func matchesNamingSchema(schema, shortName string) bool {
	s := strings.TrimSpace(schema)
	if s == "" {
		s = "auto-%Y-%m-%d_%H-%M"
	}
	shortName = strings.TrimSpace(shortName)
	if shortName == "" {
		return false
	}

	var pat strings.Builder
	pat.WriteString("^")
	for i := 0; i < len(s); {
		if s[i] == '%' && i+1 < len(s) {
			switch s[i+1] {
			case 'Y':
				pat.WriteString(`\d{4}`)
			case 'y', 'm', 'd', 'H', 'M', 'S':
				pat.WriteString(`\d{2}`)
			default:
				pat.WriteString(regexp.QuoteMeta(s[i : i+2]))
			}
			i += 2
			continue
		}
		pat.WriteString(regexp.QuoteMeta(s[i : i+1]))
		i++
	}
	pat.WriteString(`(_dup\d+(-\d+)?)?$`)

	re, err := regexp.Compile(pat.String())
	if err != nil {
		prefix := namingSchemaPrefix(s)
		return prefix != "" && strings.HasPrefix(shortName, prefix)
	}
	return re.MatchString(shortName)
}

func validateCronSchedule(schedule string) error {
	return cronutil.Validate(schedule)
}

// GetExcludeText returns newline-separated excluded child datasets for UI forms and tooltips.
func (t *SnapshotTask) GetExcludeText() string {
	return strings.Join(t.Exclude, "\n")
}

// ParseSnapshotExcludeDatasets parses newline- or comma-separated child dataset exclusions.
// Shorthand relative names (e.g. "replica" for parent "DATA") are expanded to "DATA/replica".
func ParseSnapshotExcludeDatasets(parentDataset, raw string) []string {
	var parts []string
	for _, line := range strings.Split(raw, "\n") {
		for _, tok := range strings.Split(line, ",") {
			if p := strings.TrimSpace(tok); p != "" {
				parts = append(parts, p)
			}
		}
	}
	return SanitizeSnapshotExcludeDatasets(parentDataset, parts)
}

// SanitizeSnapshotExcludeDatasets normalizes, validates, and deduplicates excluded child datasets.
func SanitizeSnapshotExcludeDatasets(parentDataset string, in []string) []string {
	parent := strings.TrimRight(strings.TrimSpace(parentDataset), "/")
	seen := make(map[string]bool, len(in))
	var out []string
	for _, raw := range in {
		p := strings.Trim(strings.TrimSpace(raw), "/")
		p = strings.TrimSuffix(p, "/**")
		p = strings.TrimSuffix(p, "/*")
		p = strings.TrimRight(p, "/")
		if p == "" {
			continue
		}
		if parent != "" && p != parent && !strings.HasPrefix(p, parent+"/") {
			p = parent + "/" + p
		}
		if p == parent {
			continue
		}
		if err := validate.DatasetName(p); err != nil {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// isSnapshotDatasetExcluded returns true if ds matches any excluded dataset or is a descendant of one.
func isSnapshotDatasetExcluded(ds, parentDataset string, excludes []string) bool {
	if len(excludes) == 0 || ds == "" {
		return false
	}
	norm := SanitizeSnapshotExcludeDatasets(parentDataset, excludes)
	for _, ex := range norm {
		if ds == ex || strings.HasPrefix(ds, ex+"/") {
			return true
		}
	}
	return false
}

// GetKeepFor formats the retention period like TrueNAS SCALE ("2 week(s)").
func (t *SnapshotTask) GetKeepFor() string {
	val := t.LifetimeValue
	if val <= 0 {
		val = 2
	}
	unit := t.LifetimeUnit
	if unit == "" {
		unit = "week(s)"
	}
	return fmt.Sprintf("%d %s", val, unit)
}

// GetFrequency returns a TrueNAS-style human readable frequency string.
func (t *SnapshotTask) GetFrequency() string {
	if strings.TrimSpace(t.FrequencyText) != "" {
		return t.FrequencyText
	}
	return cronutil.FormatFrequency(t.Schedule, "Every day")
}

// GetNextRun returns a human-readable estimate for the next scheduled run.
func (t *SnapshotTask) GetNextRun() string {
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

// GetLastRun returns a human-readable relative string for the last execution.
func (t *SnapshotTask) GetLastRun() string {
	if t.LastRun.IsZero() {
		if strings.TrimSpace(t.LastRunText) != "" {
			return t.LastRunText
		}
		return "Never"
	}
	return cronutil.FormatRelativePast(time.Since(t.LastRun))
}

// GetStateClass maps the task state to CSS class suffixes in style.css.
func (t *SnapshotTask) GetStateClass() string {
	switch strings.ToUpper(t.State) {
	case "RUNNING":
		return "running"
	case "COMPLETED":
		return "completed"
	case "FAILED":
		return "failed"
	default:
		return "idle"
	}
}

// GetStateLabel returns the capitalized TrueNAS state pill text.
func (t *SnapshotTask) GetStateLabel() string {
	switch strings.ToUpper(t.State) {
	case "RUNNING":
		return "Running"
	case "COMPLETED":
		return "Completed"
	case "FAILED":
		return "Failed"
	default:
		return "Idle"
	}
}

func matchesCronSchedule(schedule string, tm time.Time) bool {
	return cronutil.Matches(schedule, tm)
}

func computeNextCronTime(schedule string, from time.Time) time.Time {
	return cronutil.NextRun(schedule, from)
}

func (m *Manager) initSnapshotTasksLocked() {
	if m.snapTasks == nil {
		m.snapTasks = make(map[string]*SnapshotTask)
	}
	if m.snapTaskConfigPath == "" {
		m.snapTaskConfigPath = defaultSnapshotTasksPath
	}

	if !m.mockMode {
		m.loadSnapshotTasksConfigLocked()
		return
	}

	// Seed default TrueNAS-style snapshot tasks when running in mock mode or on first boot.
	lastRunDefault := time.Now().Add(-17 * time.Hour)
	seed := []*SnapshotTask{
		{
			ID:               "snap_data_daily",
			Dataset:          "DATA",
			Recursive:        true,
			LifetimeValue:    2,
			LifetimeUnit:     "week(s)",
			NamingSchema:     "auto-%Y-%m-%d_%H-%M",
			Schedule:         "0 0 * * *",
			FrequencyText:    "At 00:00 (12:00 AM), every day,...",
			Enabled:          true,
			State:            "COMPLETED",
			LastRun:          lastRunDefault,
			LastMessage:      "Snapshot DATA@auto completed cleanly",
			SnapshotsCreated: 14,
		},
		{
			ID:               "snap_media_daily",
			Dataset:          "MEDIA-12TB",
			Recursive:        true,
			LifetimeValue:    2,
			LifetimeUnit:     "week(s)",
			NamingSchema:     "auto-%Y-%m-%d_%H-%M",
			Schedule:         "0 0 * * *",
			FrequencyText:    "At 00:00 (12:00 AM), every day,...",
			Enabled:          true,
			State:            "COMPLETED",
			LastRun:          lastRunDefault,
			LastMessage:      "Snapshot MEDIA-12TB@auto completed cleanly",
			SnapshotsCreated: 14,
		},
		{
			ID:               "snap_mail_daily",
			Dataset:          "SSD-MIRROR/mail-archiver",
			Recursive:        true,
			LifetimeValue:    2,
			LifetimeUnit:     "week(s)",
			NamingSchema:     "auto-%Y-%m-%d_%H-%M",
			Schedule:         "0 0 * * *",
			FrequencyText:    "At 00:00 (12:00 AM), every day,...",
			Enabled:          true,
			State:            "COMPLETED",
			LastRun:          lastRunDefault,
			LastMessage:      "Snapshot SSD-MIRROR/mail-archiver@auto completed cleanly",
			SnapshotsCreated: 14,
		},
	}

	for _, t := range seed {
		m.snapTasks[t.ID] = t
	}
	if !m.mockMode {
		m.saveSnapshotTasksConfigLocked()
	}
}

func (m *Manager) loadSnapshotTasksConfigLocked() bool {
	data, err := os.ReadFile(m.snapTaskConfigPath)
	if err != nil {
		return false
	}
	var list []*SnapshotTask
	if err := json.Unmarshal(data, &list); err != nil {
		return false
	}
	for _, t := range list {
		if t != nil && t.ID != "" {
			if t.State == "RUNNING" {
				t.State = "IDLE"
			}
			m.snapTasks[t.ID] = t
		}
	}
	return len(m.snapTasks) > 0
}

func (m *Manager) saveSnapshotTasksConfigLocked() {
	if m.mockMode {
		return
	}
	path := m.snapTaskConfigPath
	if path == "" {
		path = defaultSnapshotTasksPath
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	list := make([]*SnapshotTask, 0, len(m.snapTasks))
	for _, t := range m.snapTasks {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Dataset < list[j].Dataset
	})
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err == nil {
		_ = os.Rename(tmpPath, path)
	}
}

func cloneSnapshotTask(t *SnapshotTask) *SnapshotTask {
	if t == nil {
		return nil
	}
	cp := *t
	if len(t.Exclude) > 0 {
		cp.Exclude = append([]string(nil), t.Exclude...)
	}
	return &cp
}

// ListSnapshotTasks returns all configured Periodic Snapshot Tasks sorted by dataset.
func (m *Manager) ListSnapshotTasks() []*SnapshotTask {
	m.taskMu.RLock()
	defer m.taskMu.RUnlock()

	list := make([]*SnapshotTask, 0, len(m.snapTasks))
	for _, t := range m.snapTasks {
		list = append(list, cloneSnapshotTask(t))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Dataset == list[j].Dataset {
			return list[i].ID < list[j].ID
		}
		return list[i].Dataset < list[j].Dataset
	})
	return list
}

// SaveSnapshotTask validates and persists a new or updated Periodic Snapshot Task.
func (m *Manager) SaveSnapshotTask(task SnapshotTask) (*SnapshotTask, error) {
	task.ID = strings.TrimSpace(task.ID)
	task.Dataset = strings.TrimSpace(task.Dataset)
	task.NamingSchema = strings.TrimSpace(task.NamingSchema)
	task.Schedule = strings.TrimSpace(task.Schedule)
	task.FrequencyText = strings.TrimSpace(task.FrequencyText)

	if err := validate.DatasetName(task.Dataset); err != nil {
		return nil, err
	}
	task.Exclude = SanitizeSnapshotExcludeDatasets(task.Dataset, task.Exclude)
	if task.LifetimeValue <= 0 {
		task.LifetimeValue = 2
	}
	unit, err := normalizeLifetimeUnit(task.LifetimeUnit)
	if err != nil {
		return nil, err
	}
	task.LifetimeUnit = unit

	if task.NamingSchema == "" {
		task.NamingSchema = "auto-%Y-%m-%d_%H-%M"
	}
	sampleSnap := expandNamingSchema(task.NamingSchema, time.Now())
	if err := validate.SnapshotName(task.Dataset, sampleSnap); err != nil {
		return nil, fmt.Errorf("invalid naming schema '%s': %w", task.NamingSchema, err)
	}

	if task.Schedule == "" {
		task.Schedule = "0 0 * * *"
	}
	if err := validateCronSchedule(task.Schedule); err != nil {
		return nil, err
	}

	m.taskMu.Lock()
	defer m.taskMu.Unlock()

	if m.snapTasks == nil {
		m.snapTasks = make(map[string]*SnapshotTask)
	}
	if task.ID == "" {
		task.ID = generateTaskID()
	}

	if existing, ok := m.snapTasks[task.ID]; ok {
		// Always preserve live runtime fields when updating an existing task's configuration.
		task.State = existing.State
		task.LastRun = existing.LastRun
		task.LastMessage = existing.LastMessage
		task.SnapshotsCreated = existing.SnapshotsCreated
		task.LastRunText = existing.LastRunText
		task.NextRunText = existing.NextRunText
	} else if task.State == "" {
		task.State = "IDLE"
	}

	saved := cloneSnapshotTask(&task)
	m.snapTasks[saved.ID] = saved
	m.saveSnapshotTasksConfigLocked()
	return cloneSnapshotTask(saved), nil
}

// ToggleSnapshotTask flips or explicitly sets the Enabled status of a task.
func (m *Manager) ToggleSnapshotTask(id string, enabled *bool) (*SnapshotTask, error) {
	id = strings.TrimSpace(id)
	m.taskMu.Lock()
	defer m.taskMu.Unlock()

	t, ok := m.snapTasks[id]
	if !ok {
		return nil, fmt.Errorf("snapshot task '%s' not found", id)
	}
	if enabled != nil {
		t.Enabled = *enabled
	} else {
		t.Enabled = !t.Enabled
	}
	m.saveSnapshotTasksConfigLocked()
	return cloneSnapshotTask(t), nil
}

// DeleteSnapshotTask removes a Periodic Snapshot Task by ID.
func (m *Manager) DeleteSnapshotTask(id string) error {
	id = strings.TrimSpace(id)
	m.taskMu.Lock()
	defer m.taskMu.Unlock()

	if _, ok := m.snapTasks[id]; !ok {
		return fmt.Errorf("snapshot task '%s' not found", id)
	}
	delete(m.snapTasks, id)
	m.saveSnapshotTasksConfigLocked()
	return nil
}

func snapshotNameCollides(snaps []*Snapshot, dataset, snapName string, recursive bool) bool {
	targetSuffix := "@" + snapName
	prefix := dataset + "/"
	for _, s := range snaps {
		if s == nil {
			continue
		}
		if s.Dataset == dataset || (recursive && strings.HasPrefix(s.Dataset, prefix)) {
			if strings.HasSuffix(s.Name, targetSuffix) {
				return true
			}
		}
	}
	return false
}

// RunSnapshotTask executes a Periodic Snapshot Task immediately, creating the snapshot and pruning expired ones.
func (m *Manager) RunSnapshotTask(id string) (*SnapshotTask, string, error) {
	now := time.Now()
	taskCopy, err := m.prepareSnapshotTaskRun(id, now)
	if err != nil {
		return nil, "", err
	}
	return m.finishSnapshotTaskRun(id, taskCopy, now)
}

func (m *Manager) prepareSnapshotTaskRun(id string, now time.Time) (*SnapshotTask, error) {
	id = strings.TrimSpace(id)

	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	t, ok := m.snapTasks[id]
	if !ok {
		return nil, fmt.Errorf("snapshot task '%s' not found", id)
	}
	if strings.ToUpper(t.State) == "RUNNING" {
		return nil, fmt.Errorf("snapshot task '%s' is already running", id)
	}
	taskCopy := cloneSnapshotTask(t)
	t.State = "RUNNING"
	t.LastRun = now
	t.LastMessage = "Creating snapshot..."
	return taskCopy, nil
}

func (m *Manager) finishSnapshotTaskRun(id string, taskCopy *SnapshotTask, now time.Time) (*SnapshotTask, string, error) {
	id = strings.TrimSpace(id)
	snapName := expandNamingSchema(taskCopy.NamingSchema, now)
	if existingSnaps, err := m.ListSnapshots(); err == nil {
		if snapshotNameCollides(existingSnaps, taskCopy.Dataset, snapName, taskCopy.Recursive) {
			snapName = fmt.Sprintf("%s_dup%02d", snapName, now.Second())
			if snapshotNameCollides(existingSnaps, taskCopy.Dataset, snapName, taskCopy.Recursive) {
				snapName = fmt.Sprintf("%s-%d", snapName, now.UnixNano()%1000)
			}
		}
	}

	createErr := m.CreateSnapshotWithExcludes(taskCopy.Dataset, snapName, taskCopy.Recursive, taskCopy.Exclude)
	pruned := 0
	if createErr == nil {
		pruned = m.pruneExpiredSnapshots(taskCopy, now)
	}

	m.taskMu.Lock()
	t, ok := m.snapTasks[id]
	if !ok {
		m.taskMu.Unlock()
		return nil, "", fmt.Errorf("snapshot task '%s' was removed during execution", id)
	}
	t.LastRun = now
	if createErr != nil {
		t.State = "FAILED"
		t.LastMessage = createErr.Error()
		m.saveSnapshotTasksConfigLocked()
		cb := m.onTaskEvent
		msg := t.LastMessage
		ds := t.Dataset
		resCopy := cloneSnapshotTask(t)
		m.taskMu.Unlock()
		if cb != nil {
			cb(id, ds, "FAILED", msg)
		}
		return resCopy, "", createErr
	}

	t.State = "COMPLETED"
	t.SnapshotsCreated++
	if pruned > 0 {
		t.LastMessage = fmt.Sprintf("Created %s@%s and pruned %d expired snapshot(s)", t.Dataset, snapName, pruned)
	} else {
		t.LastMessage = fmt.Sprintf("Created snapshot %s@%s", t.Dataset, snapName)
	}
	m.saveSnapshotTasksConfigLocked()
	cb := m.onTaskEvent
	msg := t.LastMessage
	ds := t.Dataset
	resCopy := cloneSnapshotTask(t)
	m.taskMu.Unlock()
	if cb != nil {
		cb(id, ds, "COMPLETED", msg)
	}
	return resCopy, snapName, nil
}

func (m *Manager) pruneExpiredSnapshots(task *SnapshotTask, now time.Time) int {
	if task == nil || task.LifetimeValue <= 0 {
		return 0
	}
	cutoff := task.retentionCutoff(now)
	if !cutoff.Before(now) {
		return 0
	}
	snaps, err := m.ListSnapshots()
	if err != nil {
		return 0
	}
	pruned := 0

	for _, snap := range snaps {
		if snap.Created.IsZero() || !snap.Created.Before(cutoff) {
			continue
		}
		if snap.Dataset != task.Dataset && !(task.Recursive && strings.HasPrefix(snap.Dataset, task.Dataset+"/")) {
			continue
		}
		if task.Recursive && isSnapshotDatasetExcluded(snap.Dataset, task.Dataset, task.Exclude) {
			continue
		}
		atIdx := strings.Index(snap.Name, "@")
		if atIdx < 0 {
			continue
		}
		shortName := snap.Name[atIdx+1:]
		if !matchesNamingSchema(task.NamingSchema, shortName) {
			continue
		}
		if err := m.DestroySnapshot(snap.Name); err == nil {
			pruned++
		}
	}
	return pruned
}

func sameCronMinute(a, b time.Time) bool {
	if a.IsZero() {
		return false
	}
	return a.In(b.Location()).Truncate(time.Minute).Equal(b.Truncate(time.Minute))
}

func (m *Manager) runDueSnapshotTasks(now time.Time) int {
	tasks := m.ListSnapshotTasks()
	type preparedRun struct {
		id       string
		taskCopy *SnapshotTask
	}
	var due []preparedRun
	for _, t := range tasks {
		if !t.Enabled || strings.ToUpper(t.State) == "RUNNING" {
			continue
		}
		// Avoid double trigger within the same calendar minute while never skipping adjacent minutes due to jitter.
		if sameCronMinute(t.LastRun, now) {
			continue
		}
		if matchesCronSchedule(t.Schedule, now) {
			if tc, err := m.prepareSnapshotTaskRun(t.ID, now); err == nil {
				due = append(due, preparedRun{id: t.ID, taskCopy: tc})
			}
		}
	}
	for _, item := range due {
		p := item
		if m.mockMode {
			_, _, _ = m.finishSnapshotTaskRun(p.id, p.taskCopy, now)
		} else {
			go func() {
				_, _, _ = m.finishSnapshotTaskRun(p.id, p.taskCopy, now)
			}()
		}
	}
	return len(due)
}

func (m *Manager) startSnapshotScheduler() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for now := range ticker.C {
		m.runDueSnapshotTasks(now)
		m.runDueReplicationTasks(now)
	}
}

