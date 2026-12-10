package zfs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"debian-nas/internal/validate"
)

const (
	fastZfsTimeout    = 10 * time.Second
	defaultZfsTimeout = 25 * time.Second
	longZfsTimeout    = 120 * time.Second
)

func runCommand(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("command '%s %s' timed out after %v", name, strings.Join(args, " "), timeout)
	}
	return out, err
}

func runCommandOutput(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("command '%s %s' timed out after %v", name, strings.Join(args, " "), timeout)
	}
	return out, err
}

type PoolHealth string

const (
	HealthOnline   PoolHealth = "ONLINE"
	HealthDegraded PoolHealth = "DEGRADED"
	HealthFaulted  PoolHealth = "FAULTED"
	HealthOffline  PoolHealth = "OFFLINE"
	HealthUnknown  PoolHealth = "UNKNOWN"
)

type Vdev struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // disk, mirror, raidz1, raidz2, log, cache, special, spare
	Role        string `json:"role"` // e.g. "mirror-0", "raidz1-0", "stripe", "log", "cache", "special", "spare"
	Health      string `json:"health"`
	State       string `json:"state"`
	Path        string `json:"path,omitempty"`
	SizeBytes   uint64 `json:"size_bytes"`
	ReadErrors  uint64 `json:"read_errors"`
	WriteErrors uint64 `json:"write_errors"`
	CksumErrors uint64 `json:"cksum_errors"`
	IsDisk      bool   `json:"is_disk"`
}

type ScrubStatus struct {
	Active     bool      `json:"active"`
	Canceled   bool      `json:"canceled,omitempty"`
	Percentage float64   `json:"percentage"`
	BytesDone  string    `json:"bytes_done"`
	TotalBytes string    `json:"total_bytes"`
	Errors     uint64    `json:"errors"`
	Speed      string    `json:"speed"`
	TimeLeft   string    `json:"time_left"`
	LastRun    time.Time `json:"last_run"`
}

type Pool struct {
	Name          string      `json:"name"`
	Health        PoolHealth  `json:"health"`
	Topology      string      `json:"topology"`
	SizeBytes     uint64      `json:"size_bytes"`
	SizeHuman     string      `json:"size_human"`
	Allocated     uint64      `json:"allocated"`
	AllocHuman    string      `json:"alloc_human"`
	FreeBytes     uint64      `json:"free_bytes"`
	FreeHuman     string      `json:"free_human"`
	Fragmentation int         `json:"fragmentation"`
	CapPercent    int         `json:"cap_percent"`
	Vdevs         []Vdev      `json:"vdevs"`
	Scrub         ScrubStatus `json:"scrub"`
	ScrubStatus   string      `json:"scrub_status"`
	AtimeDefault  string      `json:"atime_default"`
	Autotrim      string      `json:"autotrim"`
	Autoexpand    string      `json:"autoexpand"`
	Failmode      string      `json:"failmode"`
	Compression   string      `json:"compression"`
}

type Dataset struct {
	Name           string            `json:"name"`
	Pool           string            `json:"pool"`
	Type           string            `json:"type"` // filesystem or volume
	Mountpoint     string            `json:"mountpoint"`
	UsedBytes      uint64            `json:"used_bytes"`
	UsedHuman      string            `json:"used_human"`
	AvailBytes     uint64            `json:"avail_bytes"`
	AvailableBytes uint64            `json:"available_bytes"`
	AvailHuman     string            `json:"avail_human"`
	Quota          string            `json:"quota"`
	ReadOnly       string            `json:"readonly"`
	Compression    string            `json:"compression"`
	Atime          string            `json:"atime"`
	RecordSize     string            `json:"recordsize"`
	Sync           string            `json:"sync"`
	Snapshots      int               `json:"snapshots_count"`
	Encryption     string            `json:"encryption"`
	Origin         string            `json:"origin,omitempty"`
	Properties     map[string]string `json:"properties,omitempty"`
}

type Snapshot struct {
	Name            string    `json:"name"`
	Dataset         string    `json:"dataset"`
	Created         time.Time `json:"created"`
	UsedBytes       uint64    `json:"used_bytes"`
	UsedHuman       string    `json:"used_human"`
	ReferencedBytes uint64    `json:"referenced_bytes"`
	Referenced      string    `json:"referenced"`
	DescendantCount int       `json:"descendant_count,omitempty"`
}

func isNumericGUID(s string) bool {
	if len(s) < 6 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isZfsGroupName(name string) bool {
	return strings.HasPrefix(name, "mirror") ||
		strings.HasPrefix(name, "raidz") ||
		strings.HasPrefix(name, "draid") ||
		strings.HasPrefix(name, "replacing-") ||
		strings.HasPrefix(name, "spare-") ||
		strings.HasPrefix(name, "indirect-") ||
		name == "logs" || name == "cache" || name == "special" || name == "spares" || name == "dedup"
}

func isAuxVdevType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "cache", "log", "logs", "special", "spare", "spares", "dedup":
		return true
	default:
		return false
	}
}

func syncPoolFields(p *Pool) {
	syncPoolFieldsWithMode(p, false)
}

func syncPoolFieldsWithMode(p *Pool, synthesizeHealth bool) {
	if p == nil {
		return
	}
	if p.Autotrim == "" {
		p.Autotrim = "off"
	}
	if p.Autoexpand == "" {
		p.Autoexpand = "on"
	}
	if p.Failmode == "" {
		p.Failmode = "wait"
	}
	if p.AtimeDefault == "" {
		p.AtimeDefault = "off"
	}

	var currentGroup string
	hasMirror := false
	hasRaidz1 := false
	hasRaidz2 := false
	hasRaidz3 := false
	dataDiskCount := 0
	offlineDataCount := 0

	for i := range p.Vdevs {
		v := &p.Vdevs[i]
		if v.Health == "" && v.State != "" {
			v.Health = v.State
		}
		if v.Health == "" {
			v.Health = "ONLINE"
		}
		v.State = v.Health

		isGroup := isZfsGroupName(v.Name)
		v.IsDisk = !isGroup

		if isGroup {
			currentGroup = v.Name
			if strings.HasPrefix(v.Name, "mirror") {
				hasMirror = true
			} else if strings.HasPrefix(v.Name, "raidz1") {
				hasRaidz1 = true
			} else if strings.HasPrefix(v.Name, "raidz2") {
				hasRaidz2 = true
			} else if strings.HasPrefix(v.Name, "raidz3") {
				hasRaidz3 = true
			}
		} else {
			isAux := isAuxVdevType(v.Type) || isAuxVdevType(v.Role)
			if !isAux {
				dataDiskCount++
				if v.Health != "ONLINE" {
					offlineDataCount++
				}
			}
			if v.Role == "" {
				if isAuxVdevType(v.Type) {
					v.Role = v.Type
				} else if currentGroup != "" {
					v.Role = currentGroup
				} else if v.Type != "" && v.Type != "disk" {
					v.Role = v.Type
				} else {
					v.Role = "stripe"
				}
			}
			if v.SizeBytes == 0 && p.SizeBytes > 0 && !isAux {
				v.SizeBytes = p.SizeBytes
			}
			if v.Path == "" && !isNumericGUID(v.Name) {
				v.Path = "/dev/" + v.Name
			}
		}
	}

	if p.Topology == "" {
		switch {
		case hasRaidz3:
			p.Topology = fmt.Sprintf("RAID-Z3 (%d Disks)", dataDiskCount)
		case hasRaidz2:
			p.Topology = fmt.Sprintf("RAID-Z2 (%d Disks)", dataDiskCount)
		case hasRaidz1:
			p.Topology = fmt.Sprintf("RAID-Z1 (%d Disks)", dataDiskCount)
		case hasMirror:
			p.Topology = fmt.Sprintf("MIRROR (%d Disks)", dataDiskCount)
		case dataDiskCount == 1:
			p.Topology = "SINGLE DISK"
		default:
			p.Topology = fmt.Sprintf("STRIPE (%d Disks)", dataDiskCount)
		}
	}

	// Only synthesize pool Health in mock mode or when zpool list did not supply one;
	// on real Linux systems zpool list's authoritative health (e.g. SUSPENDED, DEGRADED, FAULTED) is preserved.
	if synthesizeHealth || p.Health == "" {
		if offlineDataCount > 0 {
			if hasMirror || hasRaidz1 || hasRaidz2 || hasRaidz3 {
				if dataDiskCount > 0 && offlineDataCount >= dataDiskCount {
					p.Health = HealthFaulted
				} else {
					p.Health = HealthDegraded
				}
			} else {
				p.Health = HealthFaulted
			}
		} else if p.Health == "" || p.Health == HealthDegraded || p.Health == HealthOffline {
			p.Health = HealthOnline
		}
	}

	if p.Scrub.Active {
		if p.Scrub.Speed != "" {
			p.ScrubStatus = fmt.Sprintf("IN PROGRESS (%.1f%% done, %s)", p.Scrub.Percentage, p.Scrub.Speed)
		} else {
			p.ScrubStatus = fmt.Sprintf("IN PROGRESS (%.1f%% done)", p.Scrub.Percentage)
		}
	} else if p.Scrub.Canceled {
		if !p.Scrub.LastRun.IsZero() {
			p.ScrubStatus = fmt.Sprintf("CANCELED (%d errors on %s)", p.Scrub.Errors, p.Scrub.LastRun.Format("2006-01-02 15:04"))
		} else {
			p.ScrubStatus = fmt.Sprintf("CANCELED (%d errors)", p.Scrub.Errors)
		}
	} else if !p.Scrub.LastRun.IsZero() {
		p.ScrubStatus = fmt.Sprintf("COMPLETED (%d errors on %s)", p.Scrub.Errors, p.Scrub.LastRun.Format("2006-01-02 15:04"))
	} else {
		p.ScrubStatus = "IDLE (0 errors)"
	}
}

func syncDatasetFields(ds *Dataset) {
	if ds == nil {
		return
	}
	if ds.Type == "" {
		if strings.HasPrefix(ds.Mountpoint, "/dev/zvol") || ds.Mountpoint == "-" {
			ds.Type = "volume"
		} else {
			ds.Type = "filesystem"
		}
	}
	if ds.AvailableBytes == 0 && ds.AvailBytes > 0 {
		ds.AvailableBytes = ds.AvailBytes
	} else if ds.AvailBytes == 0 && ds.AvailableBytes > 0 {
		ds.AvailBytes = ds.AvailableBytes
	}
	if ds.Quota == "" {
		ds.Quota = "none"
	}
	if ds.ReadOnly == "" {
		ds.ReadOnly = "off"
	}
	if ds.Atime == "" {
		ds.Atime = "off"
	}
	if ds.Sync == "" {
		ds.Sync = "standard"
	}
	if ds.Encryption == "" {
		ds.Encryption = "Unencrypted"
	}
}

type ImportablePool struct {
	Name   string `json:"name"`
	ID     string `json:"id"`
	State  string `json:"state"`
	Action string `json:"action"`
	Config string `json:"config"`
}

type Manager struct {
	mu                 sync.RWMutex
	taskMu             sync.RWMutex
	replMu             sync.RWMutex
	mockMode           bool
	mockPools          map[string]*Pool
	mockDS             map[string]*Dataset
	mockSnaps          []*Snapshot
	mockExported       map[string]*ImportablePool
	mockExportedPools  map[string]*Pool
	mockExportedDS     map[string][]*Dataset
	snapTasks          map[string]*SnapshotTask
	snapTaskConfigPath string
	replTasks          map[string]*ReplicationTask
	replConfigPath     string
	onTaskEvent        func(taskID, dataset, status, message string)
}

func (m *Manager) SetOnTaskEvent(fn func(taskID, dataset, status, message string)) {
	m.taskMu.Lock()
	defer m.taskMu.Unlock()
	m.onTaskEvent = fn
}

func NewManager(mockMode bool) *Manager {
	m := &Manager{
		mockMode:           mockMode || runtime.GOOS != "linux",
		mockPools:          make(map[string]*Pool),
		mockDS:             make(map[string]*Dataset),
		mockExported:       make(map[string]*ImportablePool),
		mockExportedPools:  make(map[string]*Pool),
		mockExportedDS:     make(map[string][]*Dataset),
		snapTasks:          make(map[string]*SnapshotTask),
		snapTaskConfigPath: defaultSnapshotTasksPath,
		replTasks:          make(map[string]*ReplicationTask),
		replConfigPath:     defaultReplicationTasksPath,
	}

	if m.mockMode {
		m.initMockZFS()
	} else {
		m.ensurePoolsFailmodeWait()
	}
	m.taskMu.Lock()
	m.initSnapshotTasksLocked()
	m.taskMu.Unlock()
	m.replMu.Lock()
	m.initReplicationTasksLocked()
	m.replMu.Unlock()
	go m.startSnapshotScheduler()
	return m
}

// ensurePoolsFailmodeWait ensures all active writable ZFS pools have failmode=wait configured
// and disables zfs_vdev_failfast_mask (REQ_FAILFAST_DEV / flags 0x100) so the Linux SCSI layer
// and ZFS wait and retry during 15-25s HDD spin-ups behind SAS HBAs (e.g. Broadcom/LSI 9500-8i)
// instead of immediately failing I/O at cmd_age=0s on 'Sense Key: Not Ready'.
func (m *Manager) ensurePoolsFailmodeWait() {
	if runtime.GOOS == "linux" {
		const failfastPath = "/sys/module/zfs/parameters/zfs_vdev_failfast_mask"
		if data, err := os.ReadFile(failfastPath); err == nil {
			if strings.TrimSpace(string(data)) != "0" {
				_ = os.WriteFile(failfastPath, []byte("0\n"), 0644)
			}
		}
	}
	out, err := runCommandOutput(fastZfsTimeout, "zpool", "list", "-H", "-o", "name,failmode,readonly,health")
	if err != nil || len(out) == 0 {
		out, err = runCommandOutput(fastZfsTimeout, "zpool", "list", "-H", "-o", "name,failmode,readonly")
		if err != nil || len(out) == 0 {
			return
		}
	}
	for _, rawLine := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(strings.TrimSpace(rawLine))
		if len(fields) < 2 {
			continue
		}
		poolName := fields[0]
		failmode := strings.ToLower(fields[1])
		readonly := len(fields) >= 3 && strings.ToLower(fields[2]) == "on"
		health := ""
		if len(fields) >= 4 {
			health = strings.ToUpper(fields[3])
		}
		if !readonly && failmode != "wait" {
			_, _ = runCommand(fastZfsTimeout, "zpool", "set", "failmode=wait", poolName)
		}
		if health == "SUSPENDED" {
			_, _ = runCommand(fastZfsTimeout, "zpool", "clear", poolName)
		}
	}
}

func (m *Manager) initMockZFS() {
	m.mockExported = map[string]*ImportablePool{
		"BACKUP-VAULT": {
			Name:   "BACKUP-VAULT",
			ID:     "1483920193849182741",
			State:  "ONLINE",
			Action: "The pool was exported cleanly and can be imported directly.",
			Config: "BACKUP-VAULT ONLINE (2 Member Disks - Mirror)",
		},
	}
	m.mockPools = map[string]*Pool{
		"DATA": {
			Name:          "DATA",
			Health:        HealthOnline,
			Topology:      "MIRROR (2 Disks)",
			SizeBytes:     1936505501450,
			SizeHuman:     "1.76 TiB",
			Allocated:     353208757453,
			AllocHuman:    "328.95 GiB",
			FreeBytes:     1583296743997,
			FreeHuman:     "1.44 TiB",
			Fragmentation: 1,
			CapPercent:    18,
			AtimeDefault:  "off",
			Autotrim:      "off",
			Autoexpand:    "on",
			Compression:   "lz4",
			Vdevs: []Vdev{
				{Name: "mirror-0", Type: "mirror", Health: "ONLINE", State: "ONLINE", IsDisk: false},
				{Name: "sda", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 2000398934016, Path: "/dev/disk/by-id/ata-WDC_WD20EFAX-68B29N0_WD-WCC4M123", IsDisk: true},
				{Name: "sdb", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 2000398934016, Path: "/dev/disk/by-id/ata-WDC_WD20EFAX-68B29N0_WD-WCC4M124", IsDisk: true},
			},
			Scrub: ScrubStatus{
				Active:     false,
				Percentage: 100.0,
				Errors:     0,
				LastRun:    time.Date(2026, 10, 15, 1, 31, 42, 0, time.Local),
			},
		},
		"MEDIA-12TB": {
			Name:          "MEDIA-12TB",
			Health:        HealthOnline,
			Topology:      "SINGLE DISK",
			SizeBytes:     11852611517808,
			SizeHuman:     "10.78 TiB",
			Allocated:     4024227712860,
			AllocHuman:    "3.66 TiB",
			FreeBytes:     7828383804948,
			FreeHuman:     "7.12 TiB",
			Fragmentation: 3,
			CapPercent:    34,
			AtimeDefault:  "off",
			Autotrim:      "off",
			Autoexpand:    "on",
			Compression:   "lz4",
			Vdevs: []Vdev{
				{Name: "sdc", Type: "disk", Role: "stripe", Health: "ONLINE", State: "ONLINE", SizeBytes: 12000138625024, Path: "/dev/disk/by-id/ata-TOSHIBA_MG08ACA12TE_20E0A099", IsDisk: true},
			},
			Scrub: ScrubStatus{
				Active:     false,
				Percentage: 100.0,
				Errors:     0,
				LastRun:    time.Date(2026, 10, 10, 3, 0, 0, 0, time.Local),
			},
		},
		"SSD-MIRROR": {
			Name:          "SSD-MIRROR",
			Health:        HealthOnline,
			Topology:      "MIRROR (2 Disks)",
			SizeBytes:     245542460129,
			SizeHuman:     "228.68 GiB",
			Allocated:     1127428915,
			AllocHuman:    "1.05 GiB",
			FreeBytes:     244415031214,
			FreeHuman:     "227.63 GiB",
			Fragmentation: 0,
			CapPercent:    1,
			AtimeDefault:  "off",
			Autotrim:      "on",
			Autoexpand:    "on",
			Compression:   "lz4",
			Vdevs: []Vdev{
				{Name: "mirror-0", Type: "mirror", Health: "ONLINE", State: "ONLINE", IsDisk: false},
				{Name: "nvme0n1", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 1000204886016, Path: "/dev/disk/by-id/nvme-Samsung_SSD_980_250GB_S5GXNF0T111", IsDisk: true},
				{Name: "nvme1n1", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 1000204886016, Path: "/dev/disk/by-id/nvme-Samsung_SSD_980_250GB_S5GXNF0T112", IsDisk: true},
			},
			Scrub: ScrubStatus{
				Active:     false,
				Percentage: 100.0,
				Errors:     0,
				LastRun:    time.Date(2026, 10, 20, 2, 0, 0, 0, time.Local),
			},
		},
	}
	for _, p := range m.mockPools {
		syncPoolFields(p)
	}

	m.mockDS = map[string]*Dataset{
		"DATA": {
			Name:        "DATA",
			Pool:        "DATA",
			Mountpoint:  "/mnt/DATA",
			UsedBytes:   353208757453,
			UsedHuman:   "328.95 GiB",
			AvailBytes:  1583296743997,
			AvailHuman:  "1.44 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"DATA/Backup": {
			Name:        "DATA/Backup",
			Pool:        "DATA",
			Mountpoint:  "/mnt/DATA/Backup",
			UsedBytes:   112023594598,
			UsedHuman:   "104.33 GiB",
			AvailBytes:  1583296743997,
			AvailHuman:  "1.44 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"DATA/Fileshare": {
			Name:        "DATA/Fileshare",
			Pool:        "DATA",
			Mountpoint:  "/mnt/DATA/Fileshare",
			UsedBytes:   241164999066,
			UsedHuman:   "224.6 GiB",
			AvailBytes:  1583296743997,
			AvailHuman:  "1.44 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"DATA/Fileshare/Milena": {
			Name:        "DATA/Fileshare/Milena",
			Pool:        "DATA",
			Mountpoint:  "/mnt/DATA/Fileshare/Milena",
			UsedBytes:   179475477300,
			UsedHuman:   "167.15 GiB",
			AvailBytes:  1583296743997,
			AvailHuman:  "1.44 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"DATA/Fileshare/Niklas": {
			Name:        "DATA/Fileshare/Niklas",
			Pool:        "DATA",
			Mountpoint:  "/mnt/DATA/Fileshare/Niklas",
			UsedBytes:   61697495859,
			UsedHuman:   "57.46 GiB",
			AvailBytes:  1583296743997,
			AvailHuman:  "1.44 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"MEDIA-12TB": {
			Name:        "MEDIA-12TB",
			Pool:        "MEDIA-12TB",
			Mountpoint:  "/mnt/MEDIA-12TB",
			UsedBytes:   4024227712860,
			UsedHuman:   "3.66 TiB",
			AvailBytes:  7828383804948,
			AvailHuman:  "7.12 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "1M",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"MEDIA-12TB/data": {
			Name:        "MEDIA-12TB/data",
			Pool:        "MEDIA-12TB",
			Mountpoint:  "/mnt/MEDIA-12TB/data",
			UsedBytes:   4024227712860,
			UsedHuman:   "3.66 TiB",
			AvailBytes:  7828383804948,
			AvailHuman:  "7.12 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "1M",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"MEDIA-12TB/MEDIA-12TB": {
			Name:        "MEDIA-12TB/MEDIA-12TB",
			Pool:        "MEDIA-12TB",
			Mountpoint:  "/mnt/MEDIA-12TB/MEDIA-12TB",
			UsedBytes:   106496,
			UsedHuman:   "104 KiB",
			AvailBytes:  7828383804948,
			AvailHuman:  "7.12 TiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   0,
			Encryption:  "Unencrypted",
		},
		"SSD-MIRROR": {
			Name:        "SSD-MIRROR",
			Pool:        "SSD-MIRROR",
			Mountpoint:  "/mnt/SSD-MIRROR",
			UsedBytes:   1127428915,
			UsedHuman:   "1.05 GiB",
			AvailBytes:  244415031214,
			AvailHuman:  "227.63 GiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
		"SSD-MIRROR/mail-archiver": {
			Name:        "SSD-MIRROR/mail-archiver",
			Pool:        "SSD-MIRROR",
			Mountpoint:  "/mnt/SSD-MIRROR/mail-archiver",
			UsedBytes:   1127428915,
			UsedHuman:   "1.05 GiB",
			AvailBytes:  244415031214,
			AvailHuman:  "227.63 GiB",
			Compression: "lz4",
			Atime:       "off",
			RecordSize:  "128K",
			Snapshots:   14,
			Encryption:  "Unencrypted",
		},
	}
	for _, ds := range m.mockDS {
		syncDatasetFields(ds)
	}

	m.mockSnaps = []*Snapshot{
		{
			Name:            "DATA@auto-2026-10-27-0000",
			Dataset:         "DATA",
			Created:         time.Now().Add(-11 * time.Hour),
			UsedBytes:       1258291,
			UsedHuman:       "1.2 MiB",
			ReferencedBytes: 348356784128,
			Referenced:      "324.43 GiB",
		},
		{
			Name:            "MEDIA-12TB@auto-2026-10-27-0000",
			Dataset:         "MEDIA-12TB",
			Created:         time.Now().Add(-11 * time.Hour),
			UsedBytes:       98304,
			UsedHuman:       "96 KiB",
			ReferencedBytes: 3507421839360,
			Referenced:      "3.19 TiB",
		},
		{
			Name:            "SSD-MIRROR@auto-2026-10-27-0000",
			Dataset:         "SSD-MIRROR",
			Created:         time.Now().Add(-11 * time.Hour),
			UsedBytes:       32768,
			UsedHuman:       "32 KiB",
			ReferencedBytes: 1095216640,
			Referenced:      "1.02 GiB",
		},
	}
}

// stripZfsPartition strips ZFS auto-created partition suffixes (-part1, p1, 1) from device names
func stripZfsPartition(name string) string {
	if idx := strings.LastIndex(name, "-part"); idx > 0 {
		suffix := name[idx+5:]
		allDigits := len(suffix) > 0
		for _, c := range suffix {
			if c < '0' || c > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return name[:idx]
		}
	}
	base := filepath.Base(name)
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		base = name[idx+1:]
	}
	strippedBase := base
	if strings.HasPrefix(base, "nvme") || strings.HasPrefix(base, "loop") || strings.HasPrefix(base, "mmcblk") {
		if idx := strings.LastIndexByte(base, 'p'); idx > 3 {
			suffix := base[idx+1:]
			allDigits := len(suffix) > 0
			for _, c := range suffix {
				if c < '0' || c > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				strippedBase = base[:idx]
			}
		}
	} else if strings.HasPrefix(base, "sd") || strings.HasPrefix(base, "hd") || strings.HasPrefix(base, "vd") || strings.HasPrefix(base, "xvd") {
		trimmed := strings.TrimRight(base, "0123456789")
		if len(trimmed) >= 3 && len(trimmed) < len(base) {
			strippedBase = trimmed
		}
	}
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		return name[:idx+1] + strippedBase
	}
	return strippedBase
}

// resolvePoolMember resolves a disk identifier (e.g. "sda", "/dev/sda", or by-id path)
// to the exact vdev path/name registered in the pool on Debian Linux (e.g. "/dev/sda1" or "/dev/disk/by-id/...-part1").
func (m *Manager) resolvePoolMember(pool, dev string) string {
	dev = strings.TrimSpace(dev)
	if isNumericGUID(dev) {
		return dev
	}
	devBase := stripZfsPartition(filepath.Base(dev))
	devResolved := ""
	devResolvedBase := ""
	if strings.HasPrefix(dev, "/") {
		if r, err := filepath.EvalSymlinks(dev); err == nil && r != "" {
			devResolved = r
			devResolvedBase = stripZfsPartition(filepath.Base(r))
		}
	}
	vdevs, _ := m.scanPoolStatus(pool)
	for _, v := range vdevs {
		if !v.IsDisk {
			continue
		}
		if v.Name == dev || (v.Path != "" && (v.Path == dev || filepath.Base(v.Path) == dev)) {
			if v.Path != "" {
				return v.Path
			}
			return v.Name
		}
		vBase := ""
		if v.Path != "" {
			vBase = stripZfsPartition(filepath.Base(v.Path))
		}
		vNameStripped := stripZfsPartition(v.Name)
		if (vBase != "" && (vBase == devBase || (devResolvedBase != "" && vBase == devResolvedBase))) ||
			vNameStripped == devBase || (devResolvedBase != "" && vNameStripped == devResolvedBase) {
			if v.Path != "" {
				return v.Path
			}
			return v.Name
		}
		if v.Path != "" {
			if resolved, err := filepath.EvalSymlinks(v.Path); err == nil {
				resBase := stripZfsPartition(filepath.Base(resolved))
				if resolved == dev || resBase == devBase || (devResolved != "" && (resolved == devResolved || resBase == devResolvedBase)) {
					return v.Path
				}
			}
		}
	}
	if !strings.HasPrefix(dev, "/") {
		return "/dev/" + dev
	}
	return dev
}

// GetDiskPoolMap returns maps of disk -> poolName and disk -> role for all active pools
func (m *Manager) GetDiskPoolMap() (map[string]string, map[string]string) {
	pools, err := m.ListPools()
	if err != nil {
		return make(map[string]string), make(map[string]string)
	}
	return BuildDiskPoolMap(pools)
}

// BuildDiskPoolMap builds disk -> poolName and disk -> role lookup maps from already-listed pools.
func BuildDiskPoolMap(pools []*Pool) (map[string]string, map[string]string) {
	poolMap := make(map[string]string)
	roleMap := make(map[string]string)

	for _, p := range pools {
		if p == nil {
			continue
		}
		for _, v := range p.Vdevs {
			if !v.IsDisk {
				continue
			}
			for _, key := range []string{v.Name, stripZfsPartition(v.Name)} {
				if key != "" {
					poolMap[key] = p.Name
					roleMap[key] = v.Role
				}
			}
			if v.Path != "" {
				base := filepath.Base(v.Path)
				for _, key := range []string{v.Path, stripZfsPartition(v.Path), base, stripZfsPartition(base)} {
					if key != "" {
						poolMap[key] = p.Name
						roleMap[key] = v.Role
					}
				}
				if resolved, err := filepath.EvalSymlinks(v.Path); err == nil && resolved != "" {
					resBase := filepath.Base(resolved)
					for _, key := range []string{resolved, stripZfsPartition(resolved), resBase, stripZfsPartition(resBase)} {
						if key != "" {
							poolMap[key] = p.Name
							roleMap[key] = v.Role
						}
					}
				}
			}
		}
	}
	return poolMap, roleMap
}

// ListPools retrieves all pools and their health
func (m *Manager) ListPools() ([]*Pool, error) {
	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		var list []*Pool
		for _, p := range m.mockPools {
			syncPoolFieldsWithMode(p, true)
			list = append(list, p)
		}
		sort.Slice(list, func(i, j int) bool {
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
		return list, nil
	}

	pools, err := m.scanLinuxPools()
	if err == nil {
		for _, p := range pools {
			syncPoolFields(p)
		}
		sort.Slice(pools, func(i, j int) bool {
			return pools[i].Name < pools[j].Name
		})
	}
	return pools, err
}

func (m *Manager) scanLinuxPools() ([]*Pool, error) {
	out, err := runCommand(fastZfsTimeout, "zpool", "list", "-H", "-p", "-o", "name,size,alloc,free,frag,cap,health,autotrim,autoexpand,failmode")
	if err != nil {
		// Fallback without failmode if older zpool
		out, err = runCommand(fastZfsTimeout, "zpool", "list", "-H", "-p", "-o", "name,size,alloc,free,frag,cap,health,autotrim,autoexpand")
		if err != nil {
			// Fallback without autotrim/autoexpand
			out, err = runCommand(fastZfsTimeout, "zpool", "list", "-H", "-p", "-o", "name,size,alloc,free,frag,cap,health")
			if err != nil {
				outStr := strings.TrimSpace(string(out))
				if strings.Contains(outStr, "no pools available") || strings.Contains(outStr, "no pools found") || outStr == "" {
					return []*Pool{}, nil
				}
				return nil, fmt.Errorf("zpool list: %w (%s)", err, outStr)
			}
		}
	}

	pools := parseZpoolList(out, m.scanPoolStatus)
	for _, p := range pools {
		if p != nil && strings.EqualFold(string(p.Health), "SUSPENDED") {
			// Auto-resume pools that were transiently suspended during SAS HBA HDD spin-up
			if _, clearErr := runCommand(fastZfsTimeout, "zpool", "clear", p.Name); clearErr == nil {
				p.Health = HealthOnline
				p.Vdevs, p.Scrub = m.scanPoolStatus(p.Name)
				syncPoolFields(p)
			}
		}
	}
	return pools, nil
}

func parseZpoolList(out []byte, fetchStatus func(poolName string) ([]Vdev, ScrubStatus)) []*Pool {
	var pools []*Pool
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			f = strings.Fields(line)
			if len(f) < 7 {
				continue
			}
		}
		var size, alloc, free uint64
		var frag, capPct int
		fmt.Sscanf(f[1], "%d", &size)
		fmt.Sscanf(f[2], "%d", &alloc)
		fmt.Sscanf(f[3], "%d", &free)
		fmt.Sscanf(strings.TrimSuffix(f[4], "%"), "%d", &frag)
		fmt.Sscanf(strings.TrimSuffix(f[5], "%"), "%d", &capPct)

		autotrim := "off"
		autoexpand := "on"
		failmode := "wait"
		if len(f) >= 8 {
			autotrim = strings.TrimSpace(f[7])
		}
		if len(f) >= 9 {
			autoexpand = strings.TrimSpace(f[8])
		}
		if len(f) >= 10 {
			failmode = strings.TrimSpace(f[9])
		}

		poolName := strings.TrimSpace(f[0])
		var vdevs []Vdev
		var scrub ScrubStatus
		if fetchStatus != nil {
			vdevs, scrub = fetchStatus(poolName)
		}

		p := &Pool{
			Name:          poolName,
			Health:        PoolHealth(strings.TrimSpace(f[6])),
			SizeBytes:     size,
			SizeHuman:     formatZfsBytes(size),
			Allocated:     alloc,
			AllocHuman:    formatZfsBytes(alloc),
			FreeBytes:     free,
			FreeHuman:     formatZfsBytes(free),
			Fragmentation: frag,
			CapPercent:    capPct,
			Vdevs:         vdevs,
			Scrub:         scrub,
			AtimeDefault:  "off",
			Autotrim:      autotrim,
			Autoexpand:    autoexpand,
			Failmode:      failmode,
		}
		syncPoolFields(p)
		pools = append(pools, p)
	}
	return pools
}

func (m *Manager) scanPoolStatus(poolName string) ([]Vdev, ScrubStatus) {
	out, err := runCommandOutput(fastZfsTimeout, "zpool", "status", "-P", poolName)
	if err != nil {
		return nil, ScrubStatus{}
	}
	return parseZpoolStatus(bytes.NewReader(out), poolName)
}

func parseZpoolStatus(r io.Reader, poolName string) ([]Vdev, ScrubStatus) {
	var vdevs []Vdev
	var scrub ScrubStatus

	scanner := bufio.NewScanner(r)
	inScan := false
	inConfig := false
	currentGroup := ""
	auxClass := ""

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "scan:") {
			inScan = true
			scanContent := strings.TrimPrefix(trimmed, "scan:")
			parseScanLine(scanContent, &scrub)
			continue
		}

		if inScan {
			if strings.HasPrefix(trimmed, "config:") {
				inScan = false
				inConfig = true
				continue
			}
			parseScanLine(trimmed, &scrub)
			continue
		}

		if strings.HasPrefix(trimmed, "config:") {
			inConfig = true
			continue
		}

		if inConfig {
			if strings.HasPrefix(trimmed, "NAME") || trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "errors:") {
				break
			}

			parts := strings.Fields(trimmed)
			isAuxHeader := len(parts) == 1 && (parts[0] == "logs" || parts[0] == "spares" || parts[0] == "cache" || parts[0] == "special" || parts[0] == "dedup")
			if len(parts) >= 2 || isAuxHeader {
				name := parts[0]
				health := "ONLINE"
				if len(parts) >= 2 {
					health = parts[1]
				}
				if name == poolName {
					continue
				}

				var readErr, writeErr, cksumErr uint64
				if len(parts) >= 5 {
					readErr, _ = strconv.ParseUint(parts[2], 10, 64)
					writeErr, _ = strconv.ParseUint(parts[3], 10, 64)
					cksumErr, _ = strconv.ParseUint(parts[4], 10, 64)
				}

				devType := "disk"
				devPath := ""
				isDisk := true
				if name == "logs" || name == "spares" || name == "cache" || name == "special" || name == "dedup" {
					devType = name
					auxClass = name
					currentGroup = name
					isDisk = false
				} else if strings.HasPrefix(name, "mirror") {
					devType = "mirror"
					currentGroup = name
					isDisk = false
				} else if strings.HasPrefix(name, "raidz") || strings.HasPrefix(name, "draid") {
					devType = name
					currentGroup = name
					isDisk = false
				} else if strings.HasPrefix(name, "replacing-") || strings.HasPrefix(name, "spare-") || strings.HasPrefix(name, "indirect-") {
					devType = name
					isDisk = false
				} else {
					if strings.HasPrefix(name, "/") {
						devPath = name
					} else if !isNumericGUID(name) {
						devPath = "/dev/" + name
					}
					switch auxClass {
					case "logs":
						devType = "log"
					case "cache":
						devType = "cache"
					case "special":
						devType = "special"
					case "spares":
						devType = "spare"
					case "dedup":
						devType = "dedup"
					}
				}

				displayName := name
				if devPath != "" {
					displayName = stripZfsPartition(filepath.Base(name))
				}

				role := currentGroup
				if auxClass != "" && isDisk {
					role = devType
				} else if role == "" && isDisk {
					role = "stripe"
				}

				vdevs = append(vdevs, Vdev{
					Name:        displayName,
					Type:        devType,
					Role:        role,
					Health:      health,
					State:       health,
					Path:        devPath,
					ReadErrors:  readErr,
					WriteErrors: writeErr,
					CksumErrors: cksumErr,
					IsDisk:      isDisk,
				})
			}
		}
	}
	return vdevs, scrub
}

func parseScanLine(text string, scrub *ScrubStatus) {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "scrub in progress") || strings.Contains(lower, "resilver in progress") {
		scrub.Active = true
		scrub.Canceled = false
	}
	if strings.Contains(lower, "scrub repaired") || strings.Contains(lower, "resilver repaired") {
		scrub.Active = false
		scrub.Canceled = false
		scrub.Percentage = 100.0
	}
	if strings.Contains(lower, "scrub canceled") {
		scrub.Active = false
		scrub.Canceled = true
	}
	if strings.Contains(lower, "none requested") {
		scrub.Active = false
		scrub.Canceled = false
	}

	// Parse errors: e.g. "with 0 errors" or "with 2 errors"
	if idxWith := strings.Index(lower, "with "); idxWith != -1 {
		rest := text[idxWith+5:]
		if idxErr := strings.Index(strings.ToLower(rest), " error"); idxErr != -1 {
			errStr := strings.TrimSpace(rest[:idxErr])
			if e, err := strconv.ParseUint(errStr, 10, 64); err == nil {
				scrub.Errors = e
			}
		}
	}

	// Parse speed: e.g. "issued at 238M/s" or "scanned at 1.38G/s"
	for _, marker := range []string{"issued at ", "scanned at "} {
		if idx := strings.Index(lower, marker); idx != -1 {
			rest := strings.TrimSpace(text[idx+len(marker):])
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				spd := strings.TrimRight(fields[0], ",;")
				if strings.Contains(spd, "/s") {
					scrub.Speed = spd
					break
				}
			}
		}
	}

	// Parse ETA: e.g. "00:05:32 to go"
	if idxToGo := strings.Index(lower, " to go"); idxToGo != -1 {
		prefix := strings.TrimSpace(text[:idxToGo])
		if commaIdx := strings.LastIndex(prefix, ","); commaIdx != -1 {
			scrub.TimeLeft = strings.TrimSpace(prefix[commaIdx+1:])
		} else {
			parts := strings.Fields(prefix)
			if len(parts) > 0 {
				scrub.TimeLeft = parts[len(parts)-1]
			}
		}
	}

	// Parse percentage: e.g. "24.8% done" or "24.80% done"
	if idxDone := strings.Index(lower, "% done"); idxDone != -1 {
		prefix := strings.TrimSpace(text[:idxDone])
		parts := strings.Fields(prefix)
		if len(parts) > 0 {
			numStr := strings.Trim(parts[len(parts)-1], ", ")
			if p, err := strconv.ParseFloat(numStr, 64); err == nil {
				scrub.Percentage = p
			}
		}
	}

	// Parse completion/progress timestamp: e.g. "on Sun Oct 15 01:31:42 2026"
	if idxOn := strings.Index(lower, " on "); idxOn != -1 {
		dateStr := strings.TrimSpace(text[idxOn+4:])
		formats := []string{
			time.ANSIC,
			"Mon Jan 2 15:04:05 2006",
			"Mon Jan _2 15:04:05 MST 2006",
			"2006-01-02 15:04:05",
		}
		for _, f := range formats {
			if t, err := time.ParseInLocation(f, dateStr, time.Local); err == nil {
				scrub.LastRun = t
				break
			}
		}
	}
}

// ListDatasets returns all datasets
func (m *Manager) ListDatasets() ([]*Dataset, error) {
	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		var list []*Dataset
		for _, d := range m.mockDS {
			syncDatasetFields(d)
			list = append(list, d)
		}
		sort.Slice(list, func(i, j int) bool {
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
		return list, nil
	}

	snapCounts := m.getSnapshotCounts()

	out, err := runCommand(fastZfsTimeout, "zfs", "list", "-t", "filesystem,volume", "-H", "-p", "-o", "name,used,avail,mountpoint,compression,atime,recordsize,quota,readonly,type,volsize")
	if err != nil {
		// Fallback to basic columns
		out, err = runCommand(fastZfsTimeout, "zfs", "list", "-t", "filesystem,volume", "-H", "-p", "-o", "name,used,avail,mountpoint,compression,atime,recordsize")
		if err != nil {
			outStr := strings.TrimSpace(string(out))
			if strings.Contains(outStr, "no datasets available") || strings.Contains(outStr, "no pools available") || outStr == "" {
				return []*Dataset{}, nil
			}
			return nil, fmt.Errorf("zfs list: %w (%s)", err, outStr)
		}
	}

	return parseZfsDatasets(out, snapCounts), nil
}

func parseZfsDatasets(out []byte, snapCounts map[string]int) []*Dataset {
	var datasets []*Dataset
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			f = strings.Fields(line)
			if len(f) < 7 {
				continue
			}
		}
		parts := strings.Split(f[0], "/")
		poolName := parts[0]

		usedBytes, _ := strconv.ParseUint(strings.TrimSpace(f[1]), 10, 64)
		availBytes, _ := strconv.ParseUint(strings.TrimSpace(f[2]), 10, 64)
		mountpoint := strings.TrimSpace(f[3])

		quota := "none"
		readOnly := "off"
		dsType := "filesystem"
		if len(f) >= 8 && f[7] != "0" && f[7] != "-" && f[7] != "none" {
			if qBytes, err := strconv.ParseUint(strings.TrimSpace(f[7]), 10, 64); err == nil && qBytes > 0 {
				quota = formatZfsQuota(qBytes)
			} else {
				quota = strings.TrimSpace(f[7])
			}
		}
		if len(f) >= 9 {
			readOnly = strings.TrimSpace(f[8])
		}
		if len(f) >= 10 {
			dsType = strings.TrimSpace(f[9])
		}
		if dsType == "volume" {
			mountpoint = "/dev/zvol/" + f[0]
			if len(f) >= 11 {
				if volBytes, err := strconv.ParseUint(strings.TrimSpace(f[10]), 10, 64); err == nil && volBytes > 0 {
					availBytes = volBytes
				}
			}
		}

		ds := &Dataset{
			Name:           f[0],
			Pool:           poolName,
			Type:           dsType,
			Mountpoint:     mountpoint,
			UsedBytes:      usedBytes,
			UsedHuman:      formatZfsBytes(usedBytes),
			AvailBytes:     availBytes,
			AvailableBytes: availBytes,
			AvailHuman:     formatZfsBytes(availBytes),
			Quota:          quota,
			ReadOnly:       readOnly,
			Compression:    f[4],
			Atime:          f[5],
			RecordSize:     formatRecordSize(f[6]),
			Snapshots:      snapCounts[f[0]],
		}
		syncDatasetFields(ds)
		datasets = append(datasets, ds)
	}
	sort.Slice(datasets, func(i, j int) bool {
		return datasets[i].Name < datasets[j].Name
	})
	return datasets
}

func formatRecordSize(raw string) string {
	raw = strings.TrimSpace(raw)
	if b, err := strconv.ParseUint(raw, 10, 64); err == nil && b >= 1024 {
		if b >= 1024*1024 {
			return fmt.Sprintf("%dM", b/(1024*1024))
		}
		return fmt.Sprintf("%dK", b/1024)
	}
	return raw
}

func formatZfsQuota(b uint64) string {
	if b == 0 {
		return "none"
	}
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	if b >= tib && b%tib == 0 {
		return fmt.Sprintf("%dT", b/tib)
	}
	if b >= gib && b%gib == 0 {
		return fmt.Sprintf("%dG", b/gib)
	}
	if b >= mib && b%mib == 0 {
		return fmt.Sprintf("%dM", b/mib)
	}
	if b >= kib && b%kib == 0 {
		return fmt.Sprintf("%dK", b/kib)
	}
	if b >= tib {
		return fmt.Sprintf("%.2fT", float64(b)/float64(tib))
	}
	if b >= gib {
		return fmt.Sprintf("%.2fG", float64(b)/float64(gib))
	}
	if b >= mib {
		return fmt.Sprintf("%.2fM", float64(b)/float64(mib))
	}
	return fmt.Sprintf("%d", b)
}

func normalizeZfsSize(val string) string {
	v := strings.TrimSpace(val)
	lower := strings.ToLower(v)
	if lower == "" || lower == "none" || lower == "0" {
		return "none"
	}
	v = strings.ReplaceAll(v, " ", "")
	upper := strings.ToUpper(v)
	for _, suf := range []string{"IB", "B"} {
		if strings.HasSuffix(upper, suf) && len(upper) > len(suf) {
			v = v[:len(v)-len(suf)]
			break
		}
	}
	return v
}

func (m *Manager) getSnapshotCounts() map[string]int {
	counts := make(map[string]int)
	out, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-t", "snapshot", "-H", "-o", "name")
	if err != nil {
		return counts
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		parts := strings.Split(l, "@")
		if len(parts) >= 1 {
			counts[parts[0]]++
		}
	}
	return counts
}

// CreateDataset creates a dataset with 'atime=off' enabled by default!
func (m *Manager) CreateDataset(name string, compression, recordsize string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	name = strings.TrimSpace(name)
	if err := validate.DatasetName(name); err != nil {
		return fmt.Errorf("invalid dataset name: %w", err)
	}

	if compression == "" {
		compression = "lz4"
	}
	if recordsize == "" {
		recordsize = "128K"
	}
	if err := validate.DatasetProperty("compression", compression); err != nil {
		return err
	}
	if err := validate.DatasetProperty("recordsize", recordsize); err != nil {
		return err
	}

	if m.mockMode {
		parts := strings.Split(name, "/")
		pool := parts[0]
		var avail uint64 = 1546188226560
		if p, ok := m.mockPools[pool]; ok && p.FreeBytes > 0 {
			avail = p.FreeBytes
		}
		ds := &Dataset{
			Name:           name,
			Pool:           pool,
			Type:           "filesystem",
			Mountpoint:     "/mnt/" + name,
			UsedBytes:      98304,
			UsedHuman:      "96 KiB",
			AvailBytes:     avail,
			AvailableBytes: avail,
			AvailHuman:     formatZfsBytes(avail),
			Quota:          "none",
			ReadOnly:       "off",
			Compression:    compression,
			Atime:          "off", // Crucial for HDD Standby!
			RecordSize:     recordsize,
			Snapshots:      0,
		}
		syncDatasetFields(ds)
		m.mockDS[name] = ds
		return nil
	}

	// Always enforce atime=off for HDD standby safety!
	args := []string{
		"create",
		"-o", "atime=off",
		"-o", "compression=" + compression,
		"-o", "recordsize=" + recordsize,
		name,
	}

	out, err := runCommand(defaultZfsTimeout, "zfs", args...)
	if err != nil {
		return fmt.Errorf("zfs create failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// DestroyDataset deletes a dataset and its child datasets/snapshots
func (m *Manager) DestroyDataset(name string) error {
	name = strings.TrimSpace(name)
	if err := validate.DatasetName(name); err != nil {
		return fmt.Errorf("invalid dataset name: %w", err)
	}
	if !strings.Contains(name, "/") {
		return fmt.Errorf("cannot destroy root pool dataset '%s' directly; destroy the storage pool instead", name)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		for k := range m.mockDS {
			if k == name || strings.HasPrefix(k, name+"/") {
				delete(m.mockDS, k)
			}
		}
		var kept []*Snapshot
		for _, s := range m.mockSnaps {
			if s.Dataset != name && !strings.HasPrefix(s.Dataset, name+"/") {
				kept = append(kept, s)
			}
		}
		m.mockSnaps = kept
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zfs", "destroy", "-r", name)
	if err != nil {
		// Unexport NFS, close SMB shares, force-unmount deepest-first and terminate busy storage handles before retrying.
		m.releaseMountsForTarget(name, true)
		out, err = runCommand(defaultZfsTimeout, "zfs", "destroy", "-r", "-f", name)
		if err != nil {
			_, _ = runCommand(fastZfsTimeout, "exportfs", "-ra")
		}
	}
	if err != nil {
		return fmt.Errorf("zfs destroy failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func annotateSnapshotDescendants(list []*Snapshot) {
	byTag := make(map[string]map[string]bool)
	for _, s := range list {
		if s == nil {
			continue
		}
		at := strings.IndexByte(s.Name, '@')
		if at < 0 {
			continue
		}
		tag := s.Name[at+1:]
		if byTag[tag] == nil {
			byTag[tag] = make(map[string]bool)
		}
		byTag[tag][s.Dataset] = true
	}
	for _, s := range list {
		if s == nil {
			continue
		}
		at := strings.IndexByte(s.Name, '@')
		if at < 0 {
			continue
		}
		tag := s.Name[at+1:]
		prefix := s.Dataset + "/"
		count := 0
		for ds := range byTag[tag] {
			if strings.HasPrefix(ds, prefix) {
				count++
			}
		}
		s.DescendantCount = count
	}
}

func (m *Manager) listSnapshotsLocked() ([]*Snapshot, error) {
	if m.mockMode {
		list := make([]*Snapshot, len(m.mockSnaps))
		copy(list, m.mockSnaps)
		sort.Slice(list, func(i, j int) bool {
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
		annotateSnapshotDescendants(list)
		return list, nil
	}

	out, err := runCommand(fastZfsTimeout, "zfs", "list", "-t", "snapshot", "-H", "-p", "-o", "name,used,refer,creation")
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		if strings.Contains(outStr, "no datasets available") || strings.Contains(outStr, "no snapshots available") || strings.Contains(outStr, "no pools available") || outStr == "" {
			return []*Snapshot{}, nil
		}
		return nil, fmt.Errorf("zfs list snapshot: %w (%s)", err, outStr)
	}

	list := []*Snapshot{}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		parts := strings.Split(f[0], "@")
		datasetName := parts[0]
		var created time.Time
		if createdEpoch, parseErr := strconv.ParseInt(f[3], 10, 64); parseErr == nil && createdEpoch > 0 {
			created = time.Unix(createdEpoch, 0)
		}

		var usedBytes, referBytes uint64
		fmt.Sscanf(f[1], "%d", &usedBytes)
		fmt.Sscanf(f[2], "%d", &referBytes)

		list = append(list, &Snapshot{
			Name:            f[0],
			Dataset:         datasetName,
			Created:         created,
			UsedBytes:       usedBytes,
			UsedHuman:       formatZfsBytes(usedBytes),
			ReferencedBytes: referBytes,
			Referenced:      formatZfsBytes(referBytes),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})
	annotateSnapshotDescendants(list)
	return list, nil
}

// ListSnapshots returns all snapshots
func (m *Manager) ListSnapshots() ([]*Snapshot, error) {
	if m.mockMode {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return m.listSnapshotsLocked()
	}
	return m.listSnapshotsLocked()
}

// CreateSnapshot creates a manual snapshot on a single dataset or Zvol.
func (m *Manager) CreateSnapshot(dataset, snapName string) error {
	return m.CreateSnapshotRecursive(dataset, snapName, false)
}

// CreateSnapshotRecursive creates a manual snapshot, optionally recursively (-r) across all child datasets.
func (m *Manager) CreateSnapshotRecursive(dataset, snapName string, recursive bool) error {
	return m.CreateSnapshotWithExcludes(dataset, snapName, recursive, nil)
}

// CreateSnapshotWithExcludes creates a snapshot atomically across dataset and (when recursive)
// all non-excluded descendant datasets in a single OpenZFS `zfs snapshot` transaction.
func (m *Manager) CreateSnapshotWithExcludes(dataset, snapName string, recursive bool, excludes []string) error {
	dataset = strings.TrimSpace(dataset)
	snapName = strings.TrimSpace(snapName)
	if err := validate.SnapshotName(dataset, snapName); err != nil {
		return fmt.Errorf("invalid snapshot target: %w", err)
	}
	cleanExcludes := SanitizeSnapshotExcludeDatasets(dataset, excludes)

	fullName := fmt.Sprintf("%s@%s", dataset, snapName)
	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		targetDS, exists := m.mockDS[dataset]
		if !exists {
			return fmt.Errorf("dataset '%s' does not exist", dataset)
		}
		for _, s := range m.mockSnaps {
			if s.Name == fullName {
				return fmt.Errorf("snapshot '%s' already exists", fullName)
			}
		}

		now := time.Now()
		addMockSnap := func(dsName string, ds *Dataset) {
			sFull := fmt.Sprintf("%s@%s", dsName, snapName)
			for _, existing := range m.mockSnaps {
				if existing.Name == sFull {
					return
				}
			}
			var referBytes uint64 = 1073741824
			if ds != nil && ds.UsedBytes > 0 {
				referBytes = ds.UsedBytes
			}
			if ds != nil {
				ds.Snapshots++
			}
			m.mockSnaps = append(m.mockSnaps, &Snapshot{
				Name:            sFull,
				Dataset:         dsName,
				Created:         now,
				UsedBytes:       0,
				UsedHuman:       "0 B",
				ReferencedBytes: referBytes,
				Referenced:      formatZfsBytes(referBytes),
			})
		}

		addMockSnap(dataset, targetDS)
		if recursive {
			prefix := dataset + "/"
			for dsName, ds := range m.mockDS {
				if strings.HasPrefix(dsName, prefix) && !isSnapshotDatasetExcluded(dsName, dataset, cleanExcludes) {
					addMockSnap(dsName, ds)
				}
			}
		}
		return nil
	}

	var args []string
	if recursive && len(cleanExcludes) > 0 {
		listOut, listErr := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-r", "-t", "filesystem,volume", "-o", "name", dataset)
		if listErr != nil {
			return fmt.Errorf("zfs list failed while resolving snapshot excludes: %w", listErr)
		}
		args = append(args, "snapshot")
		for _, line := range strings.Split(strings.TrimSpace(string(listOut)), "\n") {
			ds := strings.TrimSpace(line)
			if ds == "" || isSnapshotDatasetExcluded(ds, dataset, cleanExcludes) {
				continue
			}
			args = append(args, fmt.Sprintf("%s@%s", ds, snapName))
		}
		if len(args) == 1 {
			args = append(args, fullName)
		}
	} else {
		args = []string{"snapshot"}
		if recursive {
			args = append(args, "-r")
		}
		args = append(args, fullName)
	}

	out, err := runCommand(defaultZfsTimeout, "zfs", args...)
	if err != nil {
		return fmt.Errorf("zfs snapshot failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RollbackSnapshot rolls back a dataset to a snapshot (destroying newer snapshots with -r).
func (m *Manager) RollbackSnapshot(snapshot string) error {
	_, _, err := m.RollbackSnapshotWithOptions(snapshot, false)
	return err
}

func (m *Manager) rollbackMockSnapshotLocked(snapshot string) error {
	parts := strings.Split(snapshot, "@")
	targetIdx := -1
	var targetSnap *Snapshot
	for i, s := range m.mockSnaps {
		if s.Name == snapshot {
			targetIdx = i
			targetSnap = s
			break
		}
	}
	if targetIdx == -1 || targetSnap == nil {
		return fmt.Errorf("snapshot '%s' does not exist", snapshot)
	}

	// Collect newer snapshots of the same dataset to be destroyed (mirroring zfs rollback -r)
	dsName := parts[0]
	newerSnaps := make(map[string]bool)
	for i, s := range m.mockSnaps {
		if s.Dataset == dsName && (s.Created.After(targetSnap.Created) || (s.Created.Equal(targetSnap.Created) && i > targetIdx)) {
			newerSnaps[s.Name] = true
		}
	}
	// Prevent rollback if a newer snapshot has dependent clones
	for _, ds := range m.mockDS {
		if newerSnaps[ds.Origin] {
			return fmt.Errorf("cannot rollback to '%s': newer snapshot '%s' has dependent clone '%s'", snapshot, ds.Origin, ds.Name)
		}
	}
	if len(newerSnaps) > 0 {
		var kept []*Snapshot
		for _, s := range m.mockSnaps {
			if !newerSnaps[s.Name] {
				kept = append(kept, s)
			}
		}
		m.mockSnaps = kept
		if ds, ok := m.mockDS[dsName]; ok {
			ds.Snapshots = max(0, ds.Snapshots-len(newerSnaps))
		}
	}
	return nil
}

// buildRollbackPlan computes which snapshots to roll back (deepest-child-first when recursive)
// and which descendant filesystems exist that will not be rolled back.
func buildRollbackPlan(dsName, snapTag string, childFilesystems []string, allSnaps []*Snapshot, recursive bool) (targets []string, skippedChildren []string) {
	snapSet := make(map[string]bool, len(allSnaps))
	for _, s := range allSnaps {
		if s != nil {
			snapSet[s.Name] = true
		}
	}

	prefix := dsName + "/"
	var descendants []string
	seen := make(map[string]bool)
	for _, child := range childFilesystems {
		child = strings.TrimSpace(child)
		if strings.HasPrefix(child, prefix) && !seen[child] {
			seen[child] = true
			descendants = append(descendants, child)
		}
	}
	// Sort deepest dataset paths first so nested mounts unmount/rollback before parents.
	sort.Slice(descendants, func(i, j int) bool {
		di := strings.Count(descendants[i], "/")
		dj := strings.Count(descendants[j], "/")
		if di != dj {
			return di > dj
		}
		return descendants[i] > descendants[j]
	})

	if recursive {
		for _, child := range descendants {
			candidate := child + "@" + snapTag
			if snapSet[candidate] {
				targets = append(targets, candidate)
			} else {
				skippedChildren = append(skippedChildren, child)
			}
		}
	} else {
		skippedChildren = append(skippedChildren, descendants...)
	}

	targets = append(targets, dsName+"@"+snapTag)
	// Restore readable ascending order for skippedChildren reporting.
	sort.Strings(skippedChildren)
	return targets, skippedChildren
}

// RollbackSnapshotWithOptions rolls back snapshot (and matching descendant snapshots when recursive=true),
// ensures target and child filesystems remain mounted afterwards, and returns rolled-back snapshots plus
// any child filesystems that were not rolled back.
func (m *Manager) RollbackSnapshotWithOptions(snapshot string, recursive bool) ([]string, []string, error) {
	snapshot = strings.TrimSpace(snapshot)
	parts := strings.Split(snapshot, "@")
	if len(parts) != 2 {
		return nil, nil, fmt.Errorf("invalid snapshot target '%s': must contain exactly one '@'", snapshot)
	}
	dsName, snapTag := parts[0], parts[1]
	if err := validate.SnapshotName(dsName, snapTag); err != nil {
		return nil, nil, fmt.Errorf("invalid snapshot name: %w", err)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		snaps, err := m.listSnapshotsLocked()
		if err != nil {
			return nil, nil, fmt.Errorf("could not list snapshots for rollback: %w", err)
		}
		var childFilesystems []string
		for name, ds := range m.mockDS {
			if ds != nil && ds.Type != "volume" && strings.HasPrefix(name, dsName+"/") {
				childFilesystems = append(childFilesystems, name)
			}
		}
		targets, skippedChildren := buildRollbackPlan(dsName, snapTag, childFilesystems, snaps, recursive)
		var rolledBack []string
		for _, targetSnap := range targets {
			if err := m.rollbackMockSnapshotLocked(targetSnap); err != nil {
				return rolledBack, skippedChildren, err
			}
			rolledBack = append(rolledBack, targetSnap)
		}
		return rolledBack, skippedChildren, nil
	}

	snaps, snapErr := m.listSnapshotsLocked()
	if snapErr != nil && recursive {
		return nil, nil, fmt.Errorf("could not list snapshots for recursive rollback: %w", snapErr)
	}

	var childFilesystems []string
	if out, err := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-r", "-t", "filesystem,volume", "-o", "name", dsName); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			name := strings.TrimSpace(line)
			if strings.HasPrefix(name, dsName+"/") {
				childFilesystems = append(childFilesystems, name)
			}
		}
	} else {
		for _, entry := range collectTargetMounts(dsName) {
			if strings.HasPrefix(entry.name, dsName+"/") {
				childFilesystems = append(childFilesystems, entry.name)
			}
		}
	}

	targets, skippedChildren := buildRollbackPlan(dsName, snapTag, childFilesystems, snaps, recursive)

	runner := m.defaultRollbackRunner()
	var rolledBack []string
	for _, targetSnap := range targets {
		targetParts := strings.SplitN(targetSnap, "@", 2)
		if err := executeZfsRollback(runner, targetSnap, targetParts[0]); err != nil {
			_ = ensureDatasetTreeMounted(runner.run, runner.collectMounts, dsName)
			return rolledBack, skippedChildren, err
		}
		rolledBack = append(rolledBack, targetSnap)
	}
	if err := ensureDatasetTreeMounted(runner.run, runner.collectMounts, dsName); err != nil {
		return rolledBack, skippedChildren, err
	}
	return rolledBack, skippedChildren, nil
}

type rollbackRunner struct {
	run           func(timeout time.Duration, name string, args ...string) ([]byte, error)
	collectMounts func(target string) []zfsMountEntry
	releaseMounts func(target string, forceKill bool)
}

func (m *Manager) defaultRollbackRunner() rollbackRunner {
	return rollbackRunner{
		run:           runCommand,
		collectMounts: collectTargetMounts,
		releaseMounts: m.releaseMountsForTarget,
	}
}

func isRollbackCloneError(lowerOut string) bool {
	return strings.Contains(lowerOut, "clones of previous snapshots exist") ||
		strings.Contains(lowerOut, "dependent clone")
}

func isRollbackBusyError(lowerOut string) bool {
	return strings.Contains(lowerOut, "busy") ||
		strings.Contains(lowerOut, "unmount") ||
		strings.Contains(lowerOut, "umount")
}

func formatRollbackError(snapshot string, out []byte, err error) error {
	outStr := strings.TrimSpace(string(out))
	lowerOut := strings.ToLower(outStr)
	if isRollbackCloneError(lowerOut) {
		return fmt.Errorf("cannot rollback to '%s': newer snapshots have dependent clones; destroy the cloned dataset(s) first (%s)", snapshot, outStr)
	}
	if outStr != "" {
		return fmt.Errorf("zfs rollback failed: %v (%s)", err, outStr)
	}
	return fmt.Errorf("zfs rollback failed: %v", err)
}

func filterMountedZfsEntries(entries []zfsMountEntry) []zfsMountEntry {
	var mounted []zfsMountEntry
	for _, e := range entries {
		mp := strings.TrimSpace(e.mountpoint)
		if e.mounted && strings.HasPrefix(mp, "/") {
			mounted = append(mounted, e)
		}
	}
	return mounted
}

func nfsExportMatchesMountpoints(exportPath string, mountpoints []string) bool {
	if !strings.HasPrefix(exportPath, "/mnt/") {
		return false
	}
	for _, mp := range mountpoints {
		if exportPath == mp ||
			strings.HasPrefix(exportPath, mp+"/") ||
			strings.HasPrefix(mp, exportPath+"/") {
			return true
		}
	}
	return false
}

// unexportNFSForMounts temporarily unexports active kernel NFS exports matching the target mountpoints.
// Returns true if any matching export was unexported (so exportfs -ra should be run after remount).
func unexportNFSForMounts(run func(time.Duration, string, ...string) ([]byte, error), entries []zfsMountEntry) bool {
	mountpoints := make([]string, 0, len(entries))
	for _, e := range entries {
		mp := strings.TrimSpace(e.mountpoint)
		if isSafeStorageMountpoint(mp) {
			mountpoints = append(mountpoints, strings.TrimRight(mp, "/"))
		}
	}
	if len(mountpoints) == 0 {
		return false
	}

	out, err := run(fastZfsTimeout, "exportfs", "-s")
	if err != nil {
		return false
	}

	unexported := false
	seen := make(map[string]bool)
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		exportPath := strings.TrimRight(fields[0], "/")
		if !nfsExportMatchesMountpoints(exportPath, mountpoints) {
			continue
		}
		clientSpec := fields[1]
		if idx := strings.IndexByte(clientSpec, '('); idx != -1 {
			clientSpec = clientSpec[:idx]
		}
		clientSpec = strings.TrimSpace(clientSpec)
		if clientSpec == "" || clientSpec == "<world>" {
			clientSpec = "*"
		}
		targetSpec := clientSpec + ":" + exportPath
		if seen[targetSpec] {
			continue
		}
		seen[targetSpec] = true
		if _, uErr := run(fastZfsTimeout, "exportfs", "-u", targetSpec); uErr == nil {
			unexported = true
		}
	}
	return unexported
}

// remountAfterRollback restores previously mounted datasets parent-first and reloads NFS exports if touched.
func remountAfterRollback(run func(time.Duration, string, ...string) ([]byte, error), toRemount []zfsMountEntry, nfsUnexported bool) error {
	var firstErr error
	// toRemount is sorted deepest-first; reverse it to mount parent datasets before child datasets.
	for i := len(toRemount) - 1; i >= 0; i-- {
		entry := toRemount[i]
		out, err := run(defaultZfsTimeout, "zfs", "mount", entry.name)
		if err != nil {
			lowerOut := strings.ToLower(string(out))
			if strings.Contains(lowerOut, "already mounted") {
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("failed to remount '%s': %v (%s)", entry.name, err, strings.TrimSpace(string(out)))
			}
		}
	}
	if nfsUnexported {
		_, _ = run(fastZfsTimeout, "exportfs", "-ra")
	}
	return firstErr
}

func executeZfsRollback(runner rollbackRunner, snapshot, dsName string) error {
	out, err := runner.run(longZfsTimeout, "zfs", "rollback", "-r", snapshot)
	if err == nil {
		return nil
	}
	lowerOut := strings.ToLower(string(out))
	if isRollbackCloneError(lowerOut) || !isRollbackBusyError(lowerOut) {
		return formatRollbackError(snapshot, out, err)
	}

	mounts := runner.collectMounts(dsName)
	toRemount := filterMountedZfsEntries(mounts)
	nfsUnexported := false
	remountHandled := false
	defer func() {
		if !remountHandled {
			_ = remountAfterRollback(runner.run, toRemount, nfsUnexported)
		}
	}()

	// Attempt 1: gracefully unmount target and nested child datasets deepest-first without killing processes.
	runner.releaseMounts(dsName, false)
	out, err = runner.run(longZfsTimeout, "zfs", "rollback", "-r", snapshot)
	if err == nil {
		remountHandled = true
		return remountAfterRollback(runner.run, toRemount, nfsUnexported)
	}
	lowerOut = strings.ToLower(string(out))
	if isRollbackCloneError(lowerOut) || !isRollbackBusyError(lowerOut) {
		return formatRollbackError(snapshot, out, err)
	}

	// Attempt 2: release kernel NFS locks and force-terminate busy handles (e.g., smbd/open shells) on /mnt/... mounts.
	if unexportNFSForMounts(runner.run, mounts) {
		nfsUnexported = true
	}
	runner.releaseMounts(dsName, true)
	out, err = runner.run(longZfsTimeout, "zfs", "rollback", "-r", snapshot)
	if err != nil {
		return formatRollbackError(snapshot, out, err)
	}
	remountHandled = true
	return remountAfterRollback(runner.run, toRemount, nfsUnexported)
}

// DestroySnapshot deletes a snapshot
func (m *Manager) DestroySnapshot(snapshot string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	snapshot = strings.TrimSpace(snapshot)
	parts := strings.Split(snapshot, "@")
	if len(parts) != 2 {
		return fmt.Errorf("invalid snapshot target '%s': must contain exactly one '@'", snapshot)
	}
	if err := validate.SnapshotName(parts[0], parts[1]); err != nil {
		return fmt.Errorf("invalid snapshot name: %w", err)
	}

	if m.mockMode {
		for _, ds := range m.mockDS {
			if ds.Origin == snapshot {
				return fmt.Errorf("cannot destroy '%s': snapshot has dependent clone '%s'", snapshot, ds.Name)
			}
		}
		found := false
		for i, s := range m.mockSnaps {
			if s.Name == snapshot {
				m.mockSnaps = append(m.mockSnaps[:i], m.mockSnaps[i+1:]...)
				if ds, ok := m.mockDS[parts[0]]; ok && ds.Snapshots > 0 {
					ds.Snapshots--
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("could not find any snapshots to destroy for '%s'", snapshot)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zfs", "destroy", snapshot)
	if err != nil {
		return fmt.Errorf("zfs destroy failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SetDatasetProperty sets a ZFS dataset property like compression, recordsize, or quota
func (m *Manager) SetDatasetProperty(dataset, property, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	dataset = strings.TrimSpace(dataset)
	property = strings.TrimSpace(strings.ToLower(property))
	value = strings.TrimSpace(value)
	if property == "quota" || property == "refquota" || property == "reservation" || property == "refreservation" {
		value = normalizeZfsSize(value)
	}
	if err := validate.DatasetName(dataset); err != nil {
		return fmt.Errorf("invalid dataset name: %w", err)
	}
	if err := validate.DatasetProperty(property, value); err != nil {
		return fmt.Errorf("invalid dataset property: %w", err)
	}

	if m.mockMode {
		if ds, ok := m.mockDS[dataset]; ok {
			switch property {
			case "compression":
				ds.Compression = value
			case "recordsize":
				ds.RecordSize = value
			case "atime":
				ds.Atime = value
			case "quota":
				ds.Quota = value
			case "readonly":
				ds.ReadOnly = value
			case "sync":
				ds.Sync = value
			}
			syncDatasetFields(ds)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zfs", "set", fmt.Sprintf("%s=%s", property, value), dataset)
	if err != nil {
		return fmt.Errorf("zfs set failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// StartScrub initiates a scrub on a pool
func (m *Manager) StartScrub(poolName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	poolName = strings.TrimSpace(poolName)
	if err := validate.PoolName(poolName); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[poolName]; ok {
			p.Scrub.Active = true
			p.Scrub.Percentage = 14.5
			p.Scrub.Speed = "512 MB/s"
			p.Scrub.TimeLeft = "1h 12m"
			syncPoolFields(p)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "scrub", poolName)
	if err != nil {
		return fmt.Errorf("zpool scrub failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// StopScrub pauses or cancels an active scrub
func (m *Manager) StopScrub(poolName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	poolName = strings.TrimSpace(poolName)
	if err := validate.PoolName(poolName); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[poolName]; ok {
			p.Scrub.Active = false
			p.Scrub.LastRun = time.Now()
			syncPoolFields(p)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "scrub", "-s", poolName)
	if err != nil {
		return fmt.Errorf("zpool scrub -s failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CreatePool creates a new ZFS pool with chosen topology, ashift, compression and atime=off
func (m *Manager) CreatePool(name, vdevType string, disks []string, ashift int, compression string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	name = strings.TrimSpace(name)
	if err := validate.PoolName(name); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if ashift < 9 || ashift > 16 {
		ashift = 12 // Default 4K sectors
	}
	if compression == "" {
		compression = "zstd"
	}
	if err := validate.DatasetProperty("compression", compression); err != nil {
		return err
	}

	var cleanDisks []string
	for _, d := range disks {
		d = strings.TrimSpace(d)
		if d == "" || d == "undefined" {
			continue
		}
		if err := validate.DevicePath(d); err != nil {
			return fmt.Errorf("invalid member device: %w", err)
		}
		if !strings.HasPrefix(d, "/") {
			d = "/dev/" + d
		}
		cleanDisks = append(cleanDisks, d)
	}
	if len(cleanDisks) == 0 {
		return fmt.Errorf("no valid block devices specified")
	}

	// Topology validation
	vdevType = strings.ToLower(strings.TrimSpace(vdevType))
	switch vdevType {
	case "mirror":
		if len(cleanDisks) < 2 {
			return fmt.Errorf("mirror topology requires at least 2 member disks (got %d)", len(cleanDisks))
		}
	case "raidz1":
		if len(cleanDisks) < 3 {
			return fmt.Errorf("raidz1 topology requires at least 3 member disks (got %d)", len(cleanDisks))
		}
	case "raidz2":
		if len(cleanDisks) < 4 {
			return fmt.Errorf("raidz2 topology requires at least 4 member disks (got %d)", len(cleanDisks))
		}
	case "raidz3":
		if len(cleanDisks) < 5 {
			return fmt.Errorf("raidz3 topology requires at least 5 member disks (got %d)", len(cleanDisks))
		}
	case "single", "stripe", "":
		vdevType = ""
	default:
		return fmt.Errorf("unsupported or invalid vdev topology: %s", vdevType)
	}

	if m.mockMode {
		if _, exists := m.mockPools[name]; exists {
			return fmt.Errorf("pool '%s' already exists", name)
		}
		var vdevs []Vdev
		role := "stripe"
		if vdevType != "" {
			role = vdevType + "-0"
			vdevs = append(vdevs, Vdev{
				Name:   role,
				Type:   vdevType,
				Health: "ONLINE",
				State:  "ONLINE",
				IsDisk: false,
			})
		}
		for _, d := range cleanDisks {
			vdevs = append(vdevs, Vdev{
				Name:      filepath.Base(d),
				Type:      "disk",
				Role:      role,
				Health:    "ONLINE",
				State:     "ONLINE",
				SizeBytes: 16000900661248,
				Path:      d,
				IsDisk:    true,
			})
		}

		rawSize := uint64(len(cleanDisks)) * 16000900661248 // 16 TB per disk mock
		if vdevType == "mirror" && len(cleanDisks) > 0 {
			rawSize = 16000900661248
		} else if vdevType == "raidz1" && len(cleanDisks) > 1 {
			rawSize = uint64(len(cleanDisks)-1) * 16000900661248
		} else if vdevType == "raidz2" && len(cleanDisks) > 2 {
			rawSize = uint64(len(cleanDisks)-2) * 16000900661248
		} else if vdevType == "raidz3" && len(cleanDisks) > 3 {
			rawSize = uint64(len(cleanDisks)-3) * 16000900661248
		}
		if rawSize == 0 {
			rawSize = 16000900661248
		}
		p := &Pool{
			Name:          name,
			Health:        HealthOnline,
			SizeBytes:     rawSize,
			SizeHuman:     formatZfsBytes(rawSize),
			Allocated:     1048576,
			AllocHuman:    "1.0 MiB",
			FreeBytes:     rawSize - 1048576,
			FreeHuman:     formatZfsBytes(rawSize - 1048576),
			Fragmentation: 0,
			CapPercent:    0,
			AtimeDefault:  "off",
			Autotrim:      "off",
			Autoexpand:    "on",
			Compression:   compression,
			Vdevs:         vdevs,
			Scrub: ScrubStatus{
				Active:     false,
				Percentage: 100.0,
				Errors:     0,
				LastRun:    time.Now(),
			},
		}
		syncPoolFields(p)
		m.mockPools[name] = p

		// Also create root dataset
		ds := &Dataset{
			Name:           name,
			Pool:           name,
			Type:           "filesystem",
			Mountpoint:     "/mnt/" + name,
			UsedBytes:      1048576,
			UsedHuman:      "1.0 MiB",
			AvailBytes:     rawSize - 1048576,
			AvailableBytes: rawSize - 1048576,
			AvailHuman:     formatZfsBytes(rawSize - 1048576),
			Compression:    compression,
			Atime:          "off",
			RecordSize:     "128K",
			Snapshots:      0,
		}
		syncDatasetFields(ds)
		m.mockDS[name] = ds
		return nil
	}

	args := []string{
		"create", "-f",
		"-m", "/mnt/" + name,
		"-o", fmt.Sprintf("ashift=%d", ashift),
		"-o", "failmode=wait",
		"-O", "atime=off",
		"-O", "compression=" + compression,
		"-O", "xattr=sa",
		"-O", "acltype=posixacl",
		name,
	}
	if vdevType != "" {
		args = append(args, vdevType)
	}
	args = append(args, cleanDisks...)

	out, err := runCommand(longZfsTimeout, "zpool", args...)
	if err != nil {
		return fmt.Errorf("zpool create failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// DestroyPool destroys a storage pool
func (m *Manager) DestroyPool(name string) error {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "/dev/")
	if err := validate.PoolName(name); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.mockPools, name)
		for ds := range m.mockDS {
			if ds == name || strings.HasPrefix(ds, name+"/") {
				delete(m.mockDS, ds)
			}
		}
		var kept []*Snapshot
		for _, s := range m.mockSnaps {
			if s.Dataset != name && !strings.HasPrefix(s.Dataset, name+"/") {
				kept = append(kept, s)
			}
		}
		m.mockSnaps = kept
		return nil
	}

	// Unmount filesystems deepest-first before pool destruction to avoid child mount busy errors.
	m.releaseMountsForTarget(name, false)

	out, err := runCommand(defaultZfsTimeout, "zpool", "destroy", "-f", name)
	if err != nil {
		// Terminate remaining processes holding storage handles and force kernel unmount before retrying.
		m.releaseMountsForTarget(name, true)
		out, err = runCommand(defaultZfsTimeout, "zpool", "destroy", "-f", name)
		if err != nil {
			_, _ = runCommand(fastZfsTimeout, "exportfs", "-ra")
		}
	}
	if err != nil {
		return fmt.Errorf("zpool destroy failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

type zfsMountEntry struct {
	name       string
	mountpoint string
	mounted    bool
	canmount   bool
}

func parseZfsMountEntries(out []byte) []zfsMountEntry {
	var mounts []zfsMountEntry
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) < 3 {
			continue
		}
		dsName := strings.TrimSpace(fields[0])
		mp := strings.TrimRight(strings.TrimSpace(fields[1]), "/")
		mounted := strings.TrimSpace(fields[2]) == "yes"
		canmount := true
		if len(fields) >= 4 && strings.TrimSpace(fields[3]) != "" {
			canmount = strings.TrimSpace(fields[3]) == "on"
		}
		if !strings.HasPrefix(mp, "/") || mp == "" {
			continue
		}
		mounts = append(mounts, zfsMountEntry{
			name:       dsName,
			mountpoint: mp,
			mounted:    mounted,
			canmount:   canmount,
		})
	}
	sort.Slice(mounts, func(i, j int) bool {
		if len(mounts[i].mountpoint) != len(mounts[j].mountpoint) {
			return len(mounts[i].mountpoint) > len(mounts[j].mountpoint)
		}
		return mounts[i].mountpoint > mounts[j].mountpoint
	})
	return mounts
}

// collectTargetMounts lists ZFS filesystems under target (or all filesystems when target == "") sorted deepest-mountpoint-first.
func collectTargetMounts(target string) []zfsMountEntry {
	args := []string{"list", "-H", "-t", "filesystem"}
	if strings.TrimSpace(target) != "" {
		args = append(args, "-r")
	}
	args = append(args, "-o", "name,mountpoint,mounted,canmount")
	if strings.TrimSpace(target) != "" {
		args = append(args, target)
	}
	out, err := runCommandOutput(fastZfsTimeout, "zfs", args...)
	if err != nil {
		return nil
	}
	return parseZfsMountEntries(out)
}

// CollectMountpointsForDataset returns all filesystem mountpoints (plus default /mnt/<ds> fallback) for a dataset tree.
func (m *Manager) CollectMountpointsForDataset(dsName string) []string {
	dsName = strings.TrimSpace(dsName)
	if dsName == "" {
		return nil
	}
	m.mu.RLock()
	mockMode := m.mockMode
	var mockMPs []string
	if mockMode {
		for name, ds := range m.mockDS {
			if ds != nil && ds.Type != "volume" && (name == dsName || strings.HasPrefix(name, dsName+"/")) {
				mp := strings.TrimRight(strings.TrimSpace(ds.Mountpoint), "/")
				if strings.HasPrefix(mp, "/") {
					mockMPs = append(mockMPs, mp)
				}
			}
		}
	}
	m.mu.RUnlock()

	if mockMode {
		if len(mockMPs) == 0 {
			return []string{"/mnt/" + dsName}
		}
		sort.Strings(mockMPs)
		return mockMPs
	}

	entries := collectTargetMounts(dsName)
	mps := make([]string, 0, len(entries)+1)
	seen := make(map[string]bool)
	for _, e := range entries {
		if e.mountpoint != "" && !seen[e.mountpoint] {
			seen[e.mountpoint] = true
			mps = append(mps, e.mountpoint)
		}
	}
	if len(mps) == 0 {
		mps = append(mps, "/mnt/"+dsName)
	}
	return mps
}

// ensureDatasetTreeMounted mounts any unmounted canmount=on filesystems under target (or all when target == "") parent-first.
func ensureDatasetTreeMounted(run func(time.Duration, string, ...string) ([]byte, error), collect func(string) []zfsMountEntry, target string) error {
	entries := collect(target)
	var firstErr error
	// entries are sorted deepest-first; walk in reverse so parents mount before children.
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.mounted || !entry.canmount || !strings.HasPrefix(entry.mountpoint, "/") {
			continue
		}
		out, err := run(defaultZfsTimeout, "zfs", "mount", entry.name)
		if err != nil {
			lowerOut := strings.ToLower(string(out))
			if strings.Contains(lowerOut, "already mounted") {
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("failed to verify/mount ZFS dataset '%s' at '%s': %v (%s)", entry.name, entry.mountpoint, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return firstErr
}

// EnsurePathMounted verifies any ZFS filesystem covering targetPath is actually mounted before share creation writes directories under /mnt.
func (m *Manager) EnsurePathMounted(targetPath string) error {
	cleanTarget := strings.TrimRight(filepath.ToSlash(filepath.Clean(strings.TrimSpace(targetPath))), "/")
	if cleanTarget == "" || !strings.HasPrefix(cleanTarget, "/mnt/") || m.mockMode {
		return nil
	}
	entries := collectTargetMounts("")
	// Filter to entries whose mountpoint is an ancestor of (or equal to) cleanTarget, keeping order parent-first.
	var matching []zfsMountEntry
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if cleanTarget == e.mountpoint || strings.HasPrefix(cleanTarget, e.mountpoint+"/") {
			matching = append(matching, e)
		}
	}
	for _, entry := range matching {
		if entry.mounted || !entry.canmount {
			continue
		}
		out, err := runCommand(defaultZfsTimeout, "zfs", "mount", entry.name)
		if err != nil {
			lowerOut := strings.ToLower(string(out))
			if strings.Contains(lowerOut, "already mounted") {
				continue
			}
			return fmt.Errorf("ZFS dataset '%s' is not mounted at '%s': %v (%s)", entry.name, entry.mountpoint, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func parseSambaSharePaths(content string) map[string]string {
	result := make(map[string]string)
	currentSection := ""
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			lowerSec := strings.ToLower(sec)
			if lowerSec == "global" || lowerSec == "homes" || lowerSec == "printers" || lowerSec == "print$" {
				currentSection = ""
			} else {
				currentSection = sec
			}
			continue
		}
		if currentSection == "" {
			continue
		}
		if eqIdx := strings.IndexByte(line, '='); eqIdx > 0 {
			key := strings.ToLower(strings.TrimSpace(line[:eqIdx]))
			if key == "path" {
				val := strings.TrimRight(filepath.ToSlash(filepath.Clean(strings.TrimSpace(line[eqIdx+1:]))), "/")
				if strings.HasPrefix(val, "/") {
					result[currentSection] = val
				}
			}
		}
	}
	return result
}

func closeSambaSharesForMountpoints(run func(time.Duration, string, ...string) ([]byte, error), entries []zfsMountEntry) {
	if len(entries) == 0 {
		return
	}
	sharePaths := make(map[string]string)
	var configFiles []string
	if _, err := os.Stat("/etc/samba/nas-shares.conf"); err == nil {
		configFiles = append(configFiles, "/etc/samba/nas-shares.conf")
	}
	if confMatches, err := filepath.Glob("/etc/samba/conf.d/*.conf"); err == nil {
		configFiles = append(configFiles, confMatches...)
	}
	for _, cfg := range configFiles {
		if data, err := os.ReadFile(cfg); err == nil {
			for name, p := range parseSambaSharePaths(string(data)) {
				sharePaths[name] = p
			}
		}
	}
	for shareName, sp := range sharePaths {
		for _, entry := range entries {
			mp := entry.mountpoint
			if sp == mp || strings.HasPrefix(sp, mp+"/") || strings.HasPrefix(mp, sp+"/") {
				_, _ = run(fastZfsTimeout, "smbcontrol", "smbd", "close-share", shareName)
				_, _ = run(fastZfsTimeout, "smbcontrol", "all", "close-share", shareName)
				break
			}
		}
	}
}

func pathInsideMount(target, mountpoint string) bool {
	if target == "" || mountpoint == "" {
		return false
	}
	cleanTarget := strings.TrimRight(target, "/")
	cleanMP := strings.TrimRight(mountpoint, "/")
	return cleanTarget == cleanMP || strings.HasPrefix(cleanTarget, cleanMP+"/")
}

func findMountHoldingPIDsWithReader(procRoot, mountpoint string, selfPid int, readlink func(string) (string, error)) []int {
	if !strings.HasPrefix(mountpoint, "/mnt/") || len(mountpoint) <= len("/mnt/") {
		return nil
	}
	procEntries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	var pids []int
	for _, pe := range procEntries {
		if !pe.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(pe.Name())
		if err != nil || pid <= 2 || pid == selfPid {
			continue
		}
		matched := false
		if cwd, err := readlink(filepath.Join(procRoot, pe.Name(), "cwd")); err == nil && pathInsideMount(cwd, mountpoint) {
			matched = true
		}
		if !matched {
			fdDir := filepath.Join(procRoot, pe.Name(), "fd")
			if fdEntries, err := os.ReadDir(fdDir); err == nil {
				for _, fe := range fdEntries {
					if target, err := readlink(filepath.Join(fdDir, fe.Name())); err == nil && pathInsideMount(target, mountpoint) {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

func findMountHoldingPIDs(mountpoint string) []int {
	return findMountHoldingPIDsWithReader("/proc", mountpoint, os.Getpid(), os.Readlink)
}

func isSafeStorageMountpoint(mp string) bool {
	mp = strings.TrimRight(strings.TrimSpace(mp), "/")
	for _, prefix := range []string{"/mnt/", "/srv/", "/storage/"} {
		if strings.HasPrefix(mp, prefix) && len(mp) > len(prefix) {
			return true
		}
	}
	return false
}

func isPathMountedFromMountinfo(mountinfoContent, mountpoint string) bool {
	target := strings.TrimRight(strings.TrimSpace(mountpoint), "/")
	if target == "" || target == "/" {
		return false
	}
	for _, line := range strings.Split(mountinfoContent, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := strings.ReplaceAll(fields[4], `\040`, " ")
		if strings.TrimRight(mp, "/") == target {
			return true
		}
	}
	return false
}

func isPathMounted(mountpoint string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		_, mpErr := runCommand(fastZfsTimeout, "mountpoint", "-q", mountpoint)
		return mpErr == nil
	}
	return isPathMountedFromMountinfo(string(data), mountpoint)
}

type mountReleaseOps struct {
	run         func(time.Duration, string, ...string) ([]byte, error)
	isMounted   func(string) bool
	termHolders func(string)
	fuserPath   string
	closeSamba  func(func(time.Duration, string, ...string) ([]byte, error), []zfsMountEntry)
	unexportNFS func(func(time.Duration, string, ...string) ([]byte, error), []zfsMountEntry) bool
}

func releaseMountsWithOps(mounts []zfsMountEntry, forceKill bool, ops mountReleaseOps) {
	if forceKill {
		if ops.unexportNFS != nil {
			_ = ops.unexportNFS(ops.run, mounts)
		}
		if ops.closeSamba != nil {
			ops.closeSamba(ops.run, mounts)
		}
	}

	for _, entry := range mounts {
		// Never run fuser/umount on datasets that are already unmounted:
		// doing so would target the underlying root filesystem '/'!
		if !entry.mounted {
			continue
		}
		if _, err := ops.run(fastZfsTimeout, "zfs", "unmount", "-f", entry.name); err == nil {
			continue
		}
		if !forceKill {
			continue
		}
		if ops.isMounted != nil && !ops.isMounted(entry.mountpoint) {
			continue
		}

		// Strictly limit process termination / fuser to active storage mountpoints under /mnt/, /srv/, or /storage/.
		if isSafeStorageMountpoint(entry.mountpoint) {
			if ops.termHolders != nil {
				ops.termHolders(entry.mountpoint)
			}
			if _, err := ops.run(fastZfsTimeout, "zfs", "unmount", "-f", entry.name); err == nil {
				continue
			}
			if (ops.isMounted == nil || ops.isMounted(entry.mountpoint)) && ops.fuserPath != "" {
				_, _ = ops.run(fastZfsTimeout, ops.fuserPath, "-km", entry.mountpoint)
			}
		}
		if _, retryErr := ops.run(fastZfsTimeout, "zfs", "unmount", "-f", entry.name); retryErr != nil {
			if ops.isMounted == nil || ops.isMounted(entry.mountpoint) {
				if _, umErr := ops.run(fastZfsTimeout, "umount", "-f", entry.mountpoint); umErr != nil {
					if ops.isMounted == nil || ops.isMounted(entry.mountpoint) {
						_, _ = ops.run(fastZfsTimeout, "umount", "-lf", entry.mountpoint)
					}
				}
			}
		}
	}
}

// releaseMountsForTarget unmounts target and any descendant ZFS filesystems deepest-first.
// When forceKill is true, active NFS exports and Samba shares on those mountpoints are closed and
// processes holding open handles inside actively mounted storage paths are terminated safely.
func (m *Manager) releaseMountsForTarget(target string, forceKill bool) {
	mounts := collectTargetMounts(target)
	if len(mounts) == 0 {
		_, _ = runCommand(fastZfsTimeout, "zfs", "unmount", "-f", target)
		return
	}

	fuserPath, _ := exec.LookPath("fuser")
	releaseMountsWithOps(mounts, forceKill, mountReleaseOps{
		run:         runCommand,
		isMounted:   isPathMounted,
		termHolders: terminateMountHolders,
		fuserPath:   fuserPath,
		closeSamba:  closeSambaSharesForMountpoints,
		unexportNFS: unexportNFSForMounts,
	})
}

// ExportPool exports a storage pool safely
func (m *Manager) ExportPool(name string) error {
	name = strings.TrimSpace(name)
	if err := validate.PoolName(name); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p, ok := m.mockPools[name]; ok {
			m.mockExported[name] = &ImportablePool{
				Name:   name,
				ID:     fmt.Sprintf("%d", time.Now().UnixNano()),
				State:  string(p.Health),
				Action: "The pool was exported cleanly and can be imported directly.",
				Config: fmt.Sprintf("%s %s (%s)", name, p.Health, p.Topology),
			}
			m.mockExportedPools[name] = p
			var savedDS []*Dataset
			for dsName, ds := range m.mockDS {
				if dsName == name || strings.HasPrefix(dsName, name+"/") {
					savedDS = append(savedDS, ds)
					delete(m.mockDS, dsName)
				}
			}
			m.mockExportedDS[name] = savedDS
			delete(m.mockPools, name)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "export", name)
	if err != nil {
		m.releaseMountsForTarget(name, false)
		out, err = runCommand(defaultZfsTimeout, "zpool", "export", "-f", name)
		if err != nil {
			m.releaseMountsForTarget(name, true)
			out, err = runCommand(defaultZfsTimeout, "zpool", "export", "-f", name)
			if err != nil {
				_, _ = runCommand(fastZfsTimeout, "exportfs", "-ra")
			}
		}
	}
	if err != nil {
		return fmt.Errorf("zpool export failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FindImportablePools scans for pools that can be imported
func (m *Manager) FindImportablePools() ([]*ImportablePool, error) {
	if m.mockMode {
		m.mu.RLock()
		defer m.mu.RUnlock()
		var list []*ImportablePool
		for _, p := range m.mockExported {
			list = append(list, p)
		}
		sort.Slice(list, func(i, j int) bool {
			return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
		})
		return list, nil
	}

	out, _ := runCommandOutput(fastZfsTimeout, "zpool", "import")
	pools := parseImportablePools(out)
	if len(pools) == 0 {
		if outByID, _ := runCommandOutput(fastZfsTimeout, "zpool", "import", "-d", "/dev/disk/by-id"); len(outByID) > 0 {
			pools = parseImportablePools(outByID)
		}
	}
	if len(pools) == 0 {
		if outDev, _ := runCommandOutput(fastZfsTimeout, "zpool", "import", "-d", "/dev"); len(outDev) > 0 {
			pools = parseImportablePools(outDev)
		}
	}
	return pools, nil
}

func parseImportablePools(out []byte) []*ImportablePool {
	var list []*ImportablePool
	if len(out) == 0 {
		return list
	}

	scanner := bufio.NewScanner(bytes.NewReader(out))
	var current *ImportablePool

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "pool:") {
			if current != nil {
				list = append(list, current)
			}
			current = &ImportablePool{
				Name: strings.TrimSpace(strings.TrimPrefix(trimmed, "pool:")),
			}
		} else if current != nil {
			if strings.HasPrefix(trimmed, "id:") {
				current.ID = strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
			} else if strings.HasPrefix(trimmed, "state:") {
				current.State = strings.TrimSpace(strings.TrimPrefix(trimmed, "state:"))
			} else if strings.HasPrefix(trimmed, "action:") {
				current.Action = strings.TrimSpace(strings.TrimPrefix(trimmed, "action:"))
			} else if strings.HasPrefix(trimmed, "status:") {
				current.Action = strings.TrimSpace(strings.TrimPrefix(trimmed, "status:"))
			} else if current.Config == "" && (strings.Contains(trimmed, "ONLINE") || strings.Contains(trimmed, "DEGRADED")) {
				current.Config = trimmed
			}
		}
	}
	if current != nil {
		list = append(list, current)
	}

	return list
}

// ImportPool imports an existing storage pool
func (m *Manager) ImportPool(nameOrID, newName string, force bool, readonly ...bool) error {
	nameOrID = strings.TrimSpace(nameOrID)
	newName = strings.TrimSpace(newName)
	if nameOrID == "" {
		return fmt.Errorf("pool name or ID is required")
	}
	if validate.PoolName(nameOrID) != nil && !isNumericGUID(nameOrID) {
		return fmt.Errorf("invalid pool name or numeric ID '%s'", nameOrID)
	}
	if newName != "" {
		if err := validate.PoolName(newName); err != nil {
			return fmt.Errorf("invalid new pool name: %w", err)
		}
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		var found *ImportablePool
		var foundKey string
		for k, p := range m.mockExported {
			if p.Name == nameOrID || p.ID == nameOrID {
				found = p
				foundKey = k
				break
			}
		}
		targetName := nameOrID
		if newName != "" {
			targetName = newName
		} else if found != nil {
			targetName = found.Name
		}

		delete(m.mockExported, foundKey)
		if savedPool, ok := m.mockExportedPools[foundKey]; ok {
			oldName := savedPool.Name
			savedPool.Name = targetName
			syncPoolFields(savedPool)
			m.mockPools[targetName] = savedPool
			delete(m.mockExportedPools, foundKey)

			if savedDS, ok := m.mockExportedDS[foundKey]; ok && len(savedDS) > 0 {
				for _, ds := range savedDS {
					if ds.Name == oldName {
						ds.Name = targetName
					} else if strings.HasPrefix(ds.Name, oldName+"/") {
						ds.Name = targetName + strings.TrimPrefix(ds.Name, oldName)
					}
					ds.Pool = targetName
					if ds.Type != "volume" {
						ds.Mountpoint = "/mnt/" + ds.Name
					} else {
						ds.Mountpoint = "/dev/zvol/" + ds.Name
					}
					syncDatasetFields(ds)
					m.mockDS[ds.Name] = ds
				}
				delete(m.mockExportedDS, foundKey)
				return nil
			}
		}

		p := &Pool{
			Name:          targetName,
			Health:        HealthOnline,
			Topology:      "MIRROR (2 Disks)",
			SizeBytes:     16000900661248,
			SizeHuman:     "14.55 TiB",
			Allocated:     348356784128,
			AllocHuman:    "324.43 GiB",
			FreeBytes:     15652543877120,
			FreeHuman:     "14.23 TiB",
			Fragmentation: 1,
			CapPercent:    2,
			AtimeDefault:  "off",
			Autotrim:      "off",
			Autoexpand:    "on",
			Compression:   "lz4",
			Vdevs: []Vdev{
				{Name: "mirror-0", Type: "mirror", Health: "ONLINE", State: "ONLINE", IsDisk: false},
				{Name: "sdd", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 16000900661248, Path: "/dev/sdd", IsDisk: true},
				{Name: "sde", Type: "disk", Role: "mirror-0", Health: "ONLINE", State: "ONLINE", SizeBytes: 16000900661248, Path: "/dev/sde", IsDisk: true},
			},
			Scrub: ScrubStatus{
				Active:     false,
				Percentage: 100.0,
				Errors:     0,
				LastRun:    time.Now().Add(-24 * time.Hour),
			},
		}
		syncPoolFields(p)
		m.mockPools[targetName] = p

		ds := &Dataset{
			Name:           targetName,
			Pool:           targetName,
			Type:           "filesystem",
			Mountpoint:     "/mnt/" + targetName,
			UsedBytes:      348356784128,
			UsedHuman:      "324.43 GiB",
			AvailBytes:     15652543877120,
			AvailableBytes: 15652543877120,
			AvailHuman:     "14.23 TiB",
			Compression:    "lz4",
			Atime:          "off",
			RecordSize:     "128K",
		}
		syncDatasetFields(ds)
		m.mockDS[targetName] = ds
		return nil
	}

	if err := executeZfsPoolImport(runCommand, collectTargetMounts, nameOrID, newName, force, readonly...); err != nil {
		return err
	}
	if len(readonly) == 0 || !readonly[0] {
		m.ensurePoolsFailmodeWait()
	}
	return nil
}

type zfsMountpointProp struct {
	name   string
	value  string
	source string
}

type zfsMountpointUpdate struct {
	dataset    string
	mountpoint string
}

func resolvePoolNameByGUID(zpoolListOut []byte, nameOrID string) string {
	target := strings.TrimSpace(nameOrID)
	if target == "" {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(zpoolListOut)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) >= 2 && strings.TrimSpace(fields[1]) == target {
			return strings.TrimSpace(fields[0])
		}
	}
	return ""
}

func parseZfsMountpointProps(out []byte) []zfsMountpointProp {
	var props []zfsMountpointProp
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		val := strings.TrimSpace(fields[1])
		src := strings.TrimSpace(fields[2])
		if name == "" {
			continue
		}
		props = append(props, zfsMountpointProp{
			name:   name,
			value:  val,
			source: src,
		})
	}
	return props
}

// planImportMountpointUpdates normalizes imported pool mountpoints to live under /mnt/<pool>
// permanently (e.g., TrueNAS /<pool> root & child datasets) while preserving none/legacy/inherit
// and non-relocated /mnt/, /srv/, /storage/ subpaths.
func planImportMountpointUpdates(targetPool, oldPoolName string, props []zfsMountpointProp) []zfsMountpointUpdate {
	targetPool = strings.TrimSpace(targetPool)
	oldPoolName = strings.TrimSpace(oldPoolName)
	if targetPool == "" {
		return nil
	}
	wantRootMP := "/mnt/" + targetPool
	var updates []zfsMountpointUpdate

	for _, p := range props {
		if p.name != targetPool && !strings.HasPrefix(p.name, targetPool+"/") {
			continue
		}
		valLower := strings.ToLower(p.value)
		if valLower == "" || valLower == "none" || valLower == "legacy" || valLower == "-" {
			continue
		}
		cleanMP := path.Clean(p.value)

		if p.name == targetPool {
			if cleanMP != wantRootMP {
				updates = append(updates, zfsMountpointUpdate{
					dataset:    p.name,
					mountpoint: wantRootMP,
				})
			}
			continue
		}

		// Inherited children automatically pick up their normalized parent's /mnt/... path.
		if p.source == "default" || strings.HasPrefix(p.source, "inherited from ") {
			continue
		}

		// If renamed during import and the old mountpoint explicitly pointed under /mnt/<oldPool>,
		// relocate it to /mnt/<targetPool> instead of colliding with an old mount path.
		if oldPoolName != "" && oldPoolName != targetPool {
			oldPrefix := "/mnt/" + oldPoolName
			if cleanMP == oldPrefix || strings.HasPrefix(cleanMP, oldPrefix+"/") {
				relocated := wantRootMP + strings.TrimPrefix(cleanMP, oldPrefix)
				if cleanMP != relocated {
					updates = append(updates, zfsMountpointUpdate{
						dataset:    p.name,
						mountpoint: relocated,
					})
				}
				continue
			}
		}

		// Keep explicit mountpoints already safely placed under standard storage roots.
		if strings.HasPrefix(cleanMP, "/mnt/") || strings.HasPrefix(cleanMP, "/srv/") || strings.HasPrefix(cleanMP, "/storage/") {
			continue
		}

		// Any other explicit mountpoint (TrueNAS /<pool>/..., /, /etc, /media, /mnt, etc.)
		// is permanently rewritten under /mnt/<dataset> before mounting.
		wantChildMP := "/mnt/" + p.name
		if cleanMP != wantChildMP {
			updates = append(updates, zfsMountpointUpdate{
				dataset:    p.name,
				mountpoint: wantChildMP,
			})
		}
	}
	return updates
}

func executeZfsPoolImport(
	runCmd func(time.Duration, string, ...string) ([]byte, error),
	collectMounts func(string) []zfsMountEntry,
	nameOrID, newName string,
	force bool,
	readonly ...bool,
) error {
	nameOrID = strings.TrimSpace(nameOrID)
	newName = strings.TrimSpace(newName)
	isReadOnly := len(readonly) > 0 && readonly[0]

	// Import with -N (do not mount yet) so foreign/TrueNAS mountpoints like /<pool>
	// or OS paths can be normalized permanently under /mnt/<pool> before mounting.
	// For read-only imports (where zfs set mountpoint is impossible), isolate mountpoints under -R /mnt.
	args := []string{"import", "-N"}
	if force {
		args = append(args, "-f")
	}
	if isReadOnly {
		args = append(args, "-o", "readonly=on", "-R", "/mnt")
	}
	args = append(args, nameOrID)
	if newName != "" {
		args = append(args, newName)
	}

	// If renaming by numeric GUID, try resolving the original pool name before import so /mnt/<old> relocations work.
	resolvedOldName := ""
	if newName != "" && isNumericGUID(nameOrID) {
		if impOut, impErr := runCmd(fastZfsTimeout, "zpool", "import"); impErr == nil {
			for _, ip := range parseImportablePools(impOut) {
				if ip.ID == nameOrID {
					resolvedOldName = ip.Name
					break
				}
			}
		}
	}

	out, err := runCmd(defaultZfsTimeout, "zpool", args...)
	if err != nil {
		imported := false
		// Fallback with -d /dev/disk/by-id and then -d /dev
		for _, devDir := range []string{"/dev/disk/by-id", "/dev"} {
			dirArgs := []string{"import", "-N", "-d", devDir}
			if force {
				dirArgs = append(dirArgs, "-f")
			}
			if isReadOnly {
				dirArgs = append(dirArgs, "-o", "readonly=on", "-R", "/mnt")
			}
			dirArgs = append(dirArgs, nameOrID)
			if newName != "" {
				dirArgs = append(dirArgs, newName)
			}
			if out2, err2 := runCmd(defaultZfsTimeout, "zpool", dirArgs...); err2 == nil {
				imported = true
				break
			} else {
				out = out2
				err = err2
			}
		}
		if !imported {
			outStr := strings.TrimSpace(string(out))
			if strings.Contains(outStr, "All unsupported features are only required for writing") && !isReadOnly {
				return fmt.Errorf("zpool import failed: pool contains newer ZFS features (e.g. from TrueNAS SCALE 24.10+ / OpenZFS 2.4). Enable 'Read-Only Import' or upgrade to OpenZFS 2.4: %s", outStr)
			}
			return fmt.Errorf("zpool import failed: %v (%s)", err, outStr)
		}
	}

	targetPool := newName
	if targetPool == "" && validate.PoolName(nameOrID) == nil {
		targetPool = nameOrID
	}
	if targetPool == "" {
		if listOut, listErr := runCmd(fastZfsTimeout, "zpool", "list", "-H", "-o", "name,guid"); listErr == nil {
			targetPool = resolvePoolNameByGUID(listOut, nameOrID)
		}
	}

	if targetPool != "" {
		// Only adjust mountpoint properties if the pool is writable
		if !isReadOnly {
			propsOut, propErr := runCmd(fastZfsTimeout, "zfs", "get", "-H", "-t", "filesystem", "-o", "name,value,source", "-r", "mountpoint", targetPool)
			if propErr == nil {
				oldPoolName := resolvedOldName
				if oldPoolName == "" && newName != "" && validate.PoolName(nameOrID) == nil {
					oldPoolName = nameOrID
				}
				for _, upd := range planImportMountpointUpdates(targetPool, oldPoolName, parseZfsMountpointProps(propsOut)) {
					if setOut, setErr := runCmd(defaultZfsTimeout, "zfs", "set", "mountpoint="+upd.mountpoint, upd.dataset); setErr != nil {
						return fmt.Errorf("pool '%s' imported without mounting, but failed to set mountpoint '%s' on '%s': %v (%s)", targetPool, upd.mountpoint, upd.dataset, setErr, strings.TrimSpace(string(setOut)))
					}
				}
			}
		}
		if mountErr := ensureDatasetTreeMounted(runCmd, collectMounts, targetPool); mountErr != nil {
			return fmt.Errorf("pool '%s' imported, but mounting failed: %w", targetPool, mountErr)
		}
	} else {
		_, _ = runCmd(defaultZfsTimeout, "zfs", "mount", "-a")
	}
	return nil
}

// TrimPool initiates a TRIM operation across all SSD / NVMe vdevs in the pool
func (m *Manager) TrimPool(name string) error {
	name = strings.TrimSpace(name)
	if err := validate.PoolName(name); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "trim", name)
	if err != nil {
		return fmt.Errorf("zpool trim failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ClearPool clears errors and device faults on a pool
func (m *Manager) ClearPool(name string) error {
	name = strings.TrimSpace(name)
	if err := validate.PoolName(name); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p, ok := m.mockPools[name]; ok {
			p.Health = HealthOnline
			p.Scrub.Errors = 0
			for i := range p.Vdevs {
				p.Vdevs[i].ReadErrors = 0
				p.Vdevs[i].WriteErrors = 0
				p.Vdevs[i].CksumErrors = 0
			}
			syncPoolFieldsWithMode(p, true)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "clear", name)
	if err != nil {
		return fmt.Errorf("zpool clear failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AddVdev expands pool capacity or adds auxiliary vdevs (log, cache, special metadata, spare)
func (m *Manager) AddVdev(pool, vdevType string, disks []string) error {
	pool = strings.TrimSpace(pool)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}

	if len(disks) == 0 {
		return fmt.Errorf("at least one disk required")
	}

	var cleanDisks []string
	for _, d := range disks {
		d = strings.TrimSpace(d)
		if d == "" || d == "undefined" {
			continue
		}
		if err := validate.DevicePath(d); err != nil {
			return fmt.Errorf("invalid member device: %w", err)
		}
		if !strings.HasPrefix(d, "/") {
			d = "/dev/" + d
		}
		cleanDisks = append(cleanDisks, d)
	}
	if len(cleanDisks) == 0 {
		return fmt.Errorf("no valid block devices specified")
	}

	vdevType = strings.ToLower(strings.TrimSpace(vdevType))
	switch vdevType {
	case "", "stripe", "single", "disk", "data", "log", "cache", "special", "spare", "dedup":
	case "mirror":
		if len(cleanDisks) < 2 {
			return fmt.Errorf("adding a mirror vdev requires at least 2 disks (got %d)", len(cleanDisks))
		}
	case "raidz", "raidz1":
		if len(cleanDisks) < 3 {
			return fmt.Errorf("adding a %s vdev requires at least 3 disks (got %d)", vdevType, len(cleanDisks))
		}
	case "raidz2":
		if len(cleanDisks) < 4 {
			return fmt.Errorf("adding a raidz2 vdev requires at least 4 disks (got %d)", len(cleanDisks))
		}
	case "raidz3":
		if len(cleanDisks) < 5 {
			return fmt.Errorf("adding a raidz3 vdev requires at least 5 disks (got %d)", len(cleanDisks))
		}
	default:
		return fmt.Errorf("invalid vdev type '%s'", vdevType)
	}

	if m.mockMode {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p, ok := m.mockPools[pool]; ok {
			role := vdevType
			if role == "" || role == "data" || role == "disk" || role == "single" {
				role = "stripe"
			}
			for _, d := range cleanDisks {
				p.Vdevs = append(p.Vdevs, Vdev{
					Name:      filepath.Base(d),
					Type:      role,
					Role:      role,
					Health:    "ONLINE",
					State:     "ONLINE",
					SizeBytes: 16000900661248,
					Path:      d,
					IsDisk:    true,
				})
			}
			if vdevType != "cache" && vdevType != "log" && vdevType != "special" && vdevType != "spare" {
				addedBytes := uint64(len(cleanDisks)) * 16000900661248
				if vdevType == "mirror" {
					addedBytes = 16000900661248
				}
				p.SizeBytes += addedBytes
				p.FreeBytes += addedBytes
				p.SizeHuman = formatZfsBytes(p.SizeBytes)
				p.FreeHuman = formatZfsBytes(p.FreeBytes)
				p.Topology = "" // recompute in syncPoolFields
			}
			syncPoolFields(p)
		}
		return nil
	}

	args := []string{"add", "-f", pool}
	if vdevType != "stripe" && vdevType != "single" && vdevType != "disk" && vdevType != "data" && vdevType != "" {
		args = append(args, vdevType)
	}
	args = append(args, cleanDisks...)

	out, err := runCommand(defaultZfsTimeout, "zpool", args...)
	if err != nil {
		return fmt.Errorf("zpool add failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AttachDisk attaches a new disk to an existing device (creating or widening a mirror)
func (m *Manager) AttachDisk(pool, existingDev, newDev string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	existingDev = strings.TrimSpace(existingDev)
	newDev = strings.TrimSpace(newDev)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.DevicePath(existingDev); err != nil {
		return fmt.Errorf("invalid existing device: %w", err)
	}
	if err := validate.DevicePath(newDev); err != nil {
		return fmt.Errorf("invalid new device: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			newBase := filepath.Base(newDev)
			hasMirrorGroup := false
			for i := range p.Vdevs {
				if strings.HasPrefix(p.Vdevs[i].Name, "mirror") {
					hasMirrorGroup = true
				}
				if p.Vdevs[i].Name == existingDev || filepath.Base(p.Vdevs[i].Path) == existingDev {
					p.Vdevs[i].Role = "mirror-0"
				}
			}
			if !hasMirrorGroup {
				p.Vdevs = append([]Vdev{{
					Name:   "mirror-0",
					Type:   "mirror",
					Health: "ONLINE",
					State:  "ONLINE",
					IsDisk: false,
				}}, p.Vdevs...)
			}
			p.Vdevs = append(p.Vdevs, Vdev{
				Name:      newBase,
				Type:      "disk",
				Role:      "mirror-0",
				Health:    "ONLINE",
				State:     "ONLINE",
				SizeBytes: p.SizeBytes,
				Path:      "/dev/" + newBase,
				IsDisk:    true,
			})
			p.Topology = "" // recompute
			syncPoolFields(p)
		}
		return nil
	}

	existingMember := m.resolvePoolMember(pool, existingDev)
	if !strings.HasPrefix(newDev, "/") {
		newDev = "/dev/" + newDev
	}
	out, err := runCommand(defaultZfsTimeout, "zpool", "attach", "-f", pool, existingMember, newDev)
	if err != nil {
		return fmt.Errorf("zpool attach failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// DetachDisk detaches a disk from a mirror vdev
func (m *Manager) DetachDisk(pool, device string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	device = strings.TrimSpace(device)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.DevicePath(device); err != nil {
		return fmt.Errorf("invalid device: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			diskCount := 0
			for _, v := range p.Vdevs {
				if v.IsDisk {
					diskCount++
				}
			}
			if diskCount <= 1 {
				return fmt.Errorf("cannot detach the only remaining disk in pool '%s'", pool)
			}
			for i, v := range p.Vdevs {
				if v.Name == device || v.Path == device || filepath.Base(v.Path) == device {
					p.Vdevs = append(p.Vdevs[:i], p.Vdevs[i+1:]...)
					break
				}
			}
			p.Topology = ""
			syncPoolFields(p)
		}
		return nil
	}

	targetMember := m.resolvePoolMember(pool, device)
	out, err := runCommand(defaultZfsTimeout, "zpool", "detach", pool, targetMember)
	if err != nil {
		return fmt.Errorf("zpool detach failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ReplaceDisk replaces a disk in a pool with another device
func (m *Manager) ReplaceDisk(pool, oldDev, newDev string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	oldDev = strings.TrimSpace(oldDev)
	newDev = strings.TrimSpace(newDev)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.DevicePath(oldDev); err != nil {
		return fmt.Errorf("invalid old device: %w", err)
	}
	if err := validate.DevicePath(newDev); err != nil {
		return fmt.Errorf("invalid new device: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			newBase := filepath.Base(newDev)
			for i, v := range p.Vdevs {
				if v.Name == oldDev || v.Path == oldDev || filepath.Base(v.Path) == oldDev {
					p.Vdevs[i].Name = newBase
					p.Vdevs[i].Path = "/dev/" + newBase
					p.Vdevs[i].Health = "ONLINE"
					p.Vdevs[i].State = "ONLINE"
					break
				}
			}
			syncPoolFields(p)
		}
		return nil
	}

	oldMember := m.resolvePoolMember(pool, oldDev)
	if !strings.HasPrefix(newDev, "/") {
		newDev = "/dev/" + newDev
	}
	out, err := runCommand(defaultZfsTimeout, "zpool", "replace", "-f", pool, oldMember, newDev)
	if err != nil {
		return fmt.Errorf("zpool replace failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// OfflineDisk sets a disk offline
func (m *Manager) OfflineDisk(pool, device string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	device = strings.TrimSpace(device)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.DevicePath(device); err != nil {
		return fmt.Errorf("invalid device: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			for i, v := range p.Vdevs {
				if v.Name == device || v.Path == device || filepath.Base(v.Path) == device {
					p.Vdevs[i].Health = "OFFLINE"
					p.Vdevs[i].State = "OFFLINE"
					break
				}
			}
			syncPoolFields(p)
		}
		return nil
	}

	targetMember := m.resolvePoolMember(pool, device)
	out, err := runCommand(defaultZfsTimeout, "zpool", "offline", pool, targetMember)
	if err != nil {
		return fmt.Errorf("zpool offline failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// OnlineDisk brings an offline disk back online
func (m *Manager) OnlineDisk(pool, device string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	device = strings.TrimSpace(device)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.DevicePath(device); err != nil {
		return fmt.Errorf("invalid device: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			for i, v := range p.Vdevs {
				if v.Name == device || v.Path == device || filepath.Base(v.Path) == device {
					p.Vdevs[i].Health = "ONLINE"
					p.Vdevs[i].State = "ONLINE"
					break
				}
			}
			syncPoolFields(p)
		}
		return nil
	}

	targetMember := m.resolvePoolMember(pool, device)
	out, err := runCommand(defaultZfsTimeout, "zpool", "online", pool, targetMember)
	if err != nil {
		return fmt.Errorf("zpool online failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SetPoolProperty sets a zpool property like autotrim, autoexpand, failmode
func (m *Manager) SetPoolProperty(pool, property, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pool = strings.TrimSpace(pool)
	property = strings.TrimSpace(strings.ToLower(property))
	value = strings.TrimSpace(value)
	if err := validate.PoolName(pool); err != nil {
		return fmt.Errorf("invalid pool name: %w", err)
	}
	if err := validate.PoolProperty(property, value); err != nil {
		return fmt.Errorf("invalid pool property: %w", err)
	}

	if m.mockMode {
		if p, ok := m.mockPools[pool]; ok {
			switch property {
			case "autotrim":
				p.Autotrim = value
			case "autoexpand":
				p.Autoexpand = value
			case "failmode":
				p.Failmode = value
			}
			syncPoolFields(p)
		}
		return nil
	}

	out, err := runCommand(defaultZfsTimeout, "zpool", "set", fmt.Sprintf("%s=%s", property, value), pool)
	if err != nil {
		return fmt.Errorf("zpool set failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CreateZvol creates a block volume for VMs, iSCSI or raw block storage
func (m *Manager) CreateZvol(name string, sizeBytes uint64, volblocksize string, sparse bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	name = strings.TrimSpace(name)
	if err := validate.DatasetName(name); err != nil {
		return fmt.Errorf("invalid zvol name: %w", err)
	}
	if !strings.Contains(name, "/") {
		return fmt.Errorf("zvol name '%s' must include pool prefix (e.g. 'DATA/my-zvol')", name)
	}
	if sizeBytes == 0 {
		return fmt.Errorf("zvol size must be greater than 0")
	}

	volblocksize = strings.TrimSpace(volblocksize)
	if volblocksize == "" {
		volblocksize = "16k"
	}
	if err := validate.DatasetProperty("recordsize", volblocksize); err != nil {
		return fmt.Errorf("invalid volblocksize: %w", err)
	}

	if m.mockMode {
		poolName := strings.Split(name, "/")[0]
		if _, ok := m.mockPools[poolName]; !ok {
			return fmt.Errorf("pool '%s' does not exist", poolName)
		}
		if _, exists := m.mockDS[name]; exists {
			return fmt.Errorf("dataset or zvol '%s' already exists", name)
		}
		ds := &Dataset{
			Name:           name,
			Pool:           poolName,
			Type:           "volume",
			Mountpoint:     "/dev/zvol/" + name,
			UsedBytes:      65536,
			UsedHuman:      "64 KiB",
			AvailBytes:     sizeBytes,
			AvailableBytes: sizeBytes,
			AvailHuman:     formatZfsBytes(sizeBytes),
			Compression:    "lz4",
			Atime:          "off",
			RecordSize:     volblocksize,
		}
		syncDatasetFields(ds)
		m.mockDS[name] = ds
		return nil
	}

	args := []string{"create", "-V", fmt.Sprintf("%d", sizeBytes), "-b", volblocksize}
	if sparse {
		args = append(args, "-s")
	}
	args = append(args, name)

	out, err := runCommand(defaultZfsTimeout, "zfs", args...)
	if err != nil {
		return fmt.Errorf("zfs create -V failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CloneSnapshot creates a writable dataset clone from a read-only snapshot
func (m *Manager) CloneSnapshot(snapshot, targetDataset string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	snapshot = strings.TrimSpace(snapshot)
	targetDataset = strings.TrimSpace(targetDataset)
	parts := strings.Split(snapshot, "@")
	if len(parts) != 2 {
		return fmt.Errorf("invalid snapshot '%s': must be dataset@snap", snapshot)
	}
	if err := validate.SnapshotName(parts[0], parts[1]); err != nil {
		return fmt.Errorf("invalid source snapshot: %w", err)
	}
	if err := validate.DatasetName(targetDataset); err != nil {
		return fmt.Errorf("invalid target dataset: %w", err)
	}
	if !strings.Contains(targetDataset, "/") {
		return fmt.Errorf("target clone '%s' must include pool prefix (e.g. '%s/clone-name')", targetDataset, strings.Split(parts[0], "/")[0])
	}
	sourcePool := strings.Split(parts[0], "/")[0]
	targetPool := strings.Split(targetDataset, "/")[0]
	if sourcePool != targetPool {
		return fmt.Errorf("cannot clone '%s' into a different pool '%s': target must be inside pool '%s'", snapshot, targetPool, sourcePool)
	}

	if m.mockMode {
		var srcSnap *Snapshot
		for _, s := range m.mockSnaps {
			if s.Name == snapshot {
				srcSnap = s
				break
			}
		}
		if srcSnap == nil {
			return fmt.Errorf("source snapshot '%s' does not exist", snapshot)
		}
		if _, exists := m.mockDS[targetDataset]; exists {
			return fmt.Errorf("target dataset '%s' already exists", targetDataset)
		}

		dsType := "filesystem"
		mountpoint := "/mnt/" + targetDataset
		recordSize := "128K"
		compression := "lz4"
		if srcDS, ok := m.mockDS[parts[0]]; ok {
			if srcDS.Type == "volume" {
				dsType = "volume"
				mountpoint = "/dev/zvol/" + targetDataset
			}
			if srcDS.RecordSize != "" {
				recordSize = srcDS.RecordSize
			}
			if srcDS.Compression != "" {
				compression = srcDS.Compression
			}
		}

		var avail uint64 = 1546188226560
		if p, ok := m.mockPools[targetPool]; ok && p.FreeBytes > 0 {
			avail = p.FreeBytes
		}
		ds := &Dataset{
			Name:           targetDataset,
			Pool:           targetPool,
			Type:           dsType,
			Mountpoint:     mountpoint,
			Origin:         snapshot,
			UsedBytes:      1048576,
			UsedHuman:      "1.0 MiB",
			AvailBytes:     avail,
			AvailableBytes: avail,
			AvailHuman:     formatZfsBytes(avail),
			Compression:    compression,
			Atime:          "off",
			RecordSize:     recordSize,
		}
		syncDatasetFields(ds)
		m.mockDS[targetDataset] = ds
		return nil
	}

	// Only apply filesystem property 'atime=off' when cloning a filesystem (zvols do not support atime).
	isFilesystem := true
	if typeOut, typeErr := runCommandOutput(fastZfsTimeout, "zfs", "list", "-H", "-p", "-o", "type", parts[0]); typeErr == nil {
		if strings.TrimSpace(string(typeOut)) == "volume" {
			isFilesystem = false
		}
	}

	args := []string{"clone"}
	if isFilesystem {
		args = append(args, "-o", "atime=off")
	}
	args = append(args, snapshot, targetDataset)

	out, err := runCommand(defaultZfsTimeout, "zfs", args...)
	if err != nil {
		return fmt.Errorf("zfs clone failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func formatZfsBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
